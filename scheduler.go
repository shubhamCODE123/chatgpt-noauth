package main

import (
	"context"
	"errors"
	"log"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

type requestState int

const (
	stateWaiting requestState = iota
	stateDispatched
	stateTimedOut
	stateCancelled
	stateRejected
)

type circuitState int

const (
	circuitClosed circuitState = iota
	circuitOpen
	circuitHalfOpen
)

func (s circuitState) String() string {
	switch s {
	case circuitClosed:
		return "closed"
	case circuitOpen:
		return "open"
	case circuitHalfOpen:
		return "half_open"
	}
	return "unknown"
}

var (
	ErrQueueFull       = errors.New("queue full")
	ErrUserQueueFull   = errors.New("user queue full")
	ErrTimeout         = errors.New("queue timeout")
	ErrCancelled       = errors.New("cancelled")
	ErrShuttingDown    = errors.New("shutting down")
	ErrCircuitOpen     = errors.New("circuit open")
	ErrCooldown        = errors.New("cooldown active")
	ErrInvalidClientID = errors.New("invalid client id")
)

type queuedRequest struct {
	mu     sync.Mutex
	state  requestState
	id     uint64
	client string
	enqAt  time.Time
	permit chan struct{}
	ctx    context.Context
	cancel context.CancelFunc
}

func (r *queuedRequest) tryTransition(from, to requestState) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state != from {
		return false
	}
	r.state = to
	return true
}

func (r *queuedRequest) getState() requestState {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state
}

type userState struct {
	active     int
	queued     int
	tokens     float64
	lastRefill time.Time
	lastSeen   time.Time
}

type schedulerConfig struct {
	rpmLimit             int
	userRpmLimit         int
	userRpmBurst         int
	maxConcurrency       int
	userMaxConcurrency   int
	maxQueue             int
	userMaxQueued        int
	queueTimeout         time.Duration
	circuitFailThreshold int
	circuitCooldown      time.Duration
	requireClientID      bool
	upstreamTimeout      time.Duration
	drainTimeout         time.Duration
}

type scheduler struct {
	cfg schedulerConfig

	mu  sync.Mutex
	now func() time.Time

	queue      []*queuedRequest
	nextID     uint64
	activeSlot int

	users map[string]*userState

	lastDispatch time.Time
	interval     time.Duration

	circuitState     circuitState
	circuitOpenedAt  time.Time
	consecutiveFails int
	cooldownUntil    time.Time

	shuttingDown bool
	stopCh       chan struct{}
	ticker       *time.Ticker
	wg           sync.WaitGroup

	lastClientIDWarn time.Time
}

func newScheduler(cfg schedulerConfig) *scheduler {
	s := &scheduler{
		cfg:          cfg,
		now:          time.Now,
		users:        make(map[string]*userState),
		stopCh:       make(chan struct{}),
		circuitState: circuitClosed,
	}
	if cfg.rpmLimit > 0 {
		s.interval = time.Minute / time.Duration(cfg.rpmLimit)
	}
	return s
}

func (s *scheduler) Start() {
	if s.cfg.rpmLimit > 0 && s.ticker == nil {
		s.ticker = time.NewTicker(s.interval)
		go func() {
			s.maybeDispatch()
			for {
				select {
				case <-s.ticker.C:
					s.maybeDispatch()
				case <-s.stopCh:
					return
				}
			}
		}()
	}
}

func (s *scheduler) Stop() {
	s.mu.Lock()
	if !s.shuttingDown {
		s.shuttingDown = true
		for _, r := range s.queue {
			r.cancel()
		}
		s.queue = nil
	}
	s.mu.Unlock()

	if s.ticker != nil {
		s.ticker.Stop()
	}
	select {
	case <-s.stopCh:
	default:
		close(s.stopCh)
	}
}

func (s *scheduler) Acquire(ctx context.Context, clientID string) (func(), error) {
	validID := clientID
	if clientID != "" {
		validID = validateClientID(clientID)
		if validID == "" {
			if s.cfg.requireClientID {
				return nil, ErrInvalidClientID
			}
			s.warnMissingClientID()
		}
	} else if s.cfg.requireClientID {
		return nil, ErrInvalidClientID
	} else {
		s.warnMissingClientID()
	}

	s.mu.Lock()
	if s.shuttingDown {
		s.mu.Unlock()
		return nil, ErrShuttingDown
	}
	if s.circuitOpenLocked() {
		s.mu.Unlock()
		return nil, ErrCircuitOpen
	}
	if s.cooldownActiveLocked() {
		s.mu.Unlock()
		return nil, ErrCooldown
	}
	if s.cfg.maxQueue > 0 && len(s.queue) >= s.cfg.maxQueue {
		s.mu.Unlock()
		return nil, ErrQueueFull
	}
	if s.cfg.maxQueue == 0 && len(s.queue) > 0 {
		s.mu.Unlock()
		return nil, ErrQueueFull
	}
	if validID != "" {
		us := s.getUserStateLocked(validID)
		if s.cfg.userMaxQueued > 0 && us.queued >= s.cfg.userMaxQueued {
			s.mu.Unlock()
			return nil, ErrUserQueueFull
		}
		if s.cfg.userMaxQueued == 0 && us.queued > 0 {
			s.mu.Unlock()
			return nil, ErrUserQueueFull
		}
	}

	s.nextID++
	req := &queuedRequest{
		id:     s.nextID,
		state:  stateWaiting,
		client: validID,
		enqAt:  s.now(),
		permit: make(chan struct{}, 1),
	}
	req.ctx, req.cancel = context.WithCancel(ctx)
	s.queue = append(s.queue, req)
	if validID != "" {
		us := s.getUserStateLocked(validID)
		us.queued++
		us.lastSeen = s.now()
	}
	s.mu.Unlock()

	s.maybeDispatch()

	var timerCh <-chan time.Time
	if s.cfg.queueTimeout > 0 {
		t := time.NewTimer(s.cfg.queueTimeout)
		defer t.Stop()
		timerCh = t.C
	}

	makeRelease := func() func() {
		s.wg.Add(1)
		var once sync.Once
		return func() {
			once.Do(func() {
				s.Release(validID)
				s.wg.Done()
			})
		}
	}

	select {
	case <-req.permit:
		if req.getState() != stateDispatched {
			s.Release(validID)
			return nil, ErrTimeout
		}
		return makeRelease(), nil
	case <-req.ctx.Done():
		s.cancelRequest(req)
		return nil, ErrCancelled
	case <-timerCh:
		if req.tryTransition(stateWaiting, stateTimedOut) {
			s.removeRequest(req)
			return nil, ErrTimeout
		}
		if req.getState() == stateDispatched {
			return makeRelease(), nil
		}
		return nil, ErrTimeout
	}
}

func (s *scheduler) cancelRequest(req *queuedRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.tryTransition(stateWaiting, stateCancelled) {
		s.removeRequestLocked(req)
		return
	}
	if req.getState() == stateDispatched {
		s.releaseSlotLocked(req.client)
		s.evictIdleLocked()
		s.maybeDispatchLocked()
	}
}

func (s *scheduler) removeRequest(req *queuedRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeRequestLocked(req)
}

func (s *scheduler) removeRequestLocked(req *queuedRequest) {
	for i, r := range s.queue {
		if r == req {
			s.queue = append(s.queue[:i], s.queue[i+1:]...)
			if req.client != "" {
				if us, ok := s.users[req.client]; ok && us.queued > 0 {
					us.queued--
				}
			}
			return
		}
	}
}

func (s *scheduler) Release(clientID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releaseSlotLocked(clientID)
	s.evictIdleLocked()
	s.maybeDispatchLocked()
}

func (s *scheduler) releaseSlotLocked(clientID string) {
	if s.activeSlot > 0 {
		s.activeSlot--
	}
	if clientID != "" {
		if us, ok := s.users[clientID]; ok {
			if us.active > 0 {
				us.active--
			}
			us.lastSeen = s.now()
		}
	}
}

func (s *scheduler) maybeDispatch() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.maybeDispatchLocked()
}

func (s *scheduler) maybeDispatchLocked() {
	if s.shuttingDown || s.circuitOpenLocked() || s.cooldownActiveLocked() {
		return
	}
	if s.cfg.maxConcurrency > 0 && s.activeSlot >= s.cfg.maxConcurrency {
		return
	}
	if s.cfg.rpmLimit > 0 && !s.lastDispatch.IsZero() && s.now().Before(s.lastDispatch.Add(s.interval)) {
		return
	}
	for i := 0; i < len(s.queue); i++ {
		r := s.queue[i]
		if r.getState() != stateWaiting {
			s.queue = append(s.queue[:i], s.queue[i+1:]...)
			i--
			continue
		}
		if !s.eligibleLocked(r) {
			continue
		}
		if !r.tryTransition(stateWaiting, stateDispatched) {
			continue
		}
		s.queue = append(s.queue[:i], s.queue[i+1:]...)
		s.activeSlot++
		if r.client != "" {
			us := s.getUserStateLocked(r.client)
			us.active++
			if us.queued > 0 {
				us.queued--
			}
			s.refillTokensLocked(us)
			us.tokens -= 1.0
			us.lastSeen = s.now()
		}
		s.lastDispatch = s.now()
		select {
		case r.permit <- struct{}{}:
		default:
			s.activeSlot--
			if r.client != "" {
				if us, ok := s.users[r.client]; ok && us.active > 0 {
					us.active--
				}
			}
		}
		return
	}
}

func (s *scheduler) eligibleLocked(r *queuedRequest) bool {
	if r.client == "" {
		return true
	}
	us := s.getUserStateLocked(r.client)
	if s.cfg.userMaxConcurrency > 0 && us.active >= s.cfg.userMaxConcurrency {
		return false
	}
	if s.cfg.userRpmLimit > 0 {
		s.refillTokensLocked(us)
		if us.tokens < 1.0 {
			return false
		}
	}
	return true
}

func (s *scheduler) refillTokensLocked(us *userState) {
	if us.lastRefill.IsZero() {
		us.lastRefill = s.now()
		if s.cfg.userRpmBurst > 0 {
			us.tokens = float64(s.cfg.userRpmBurst)
		} else {
			us.tokens = 1.0
		}
		return
	}
	if s.cfg.userRpmLimit <= 0 {
		if s.cfg.userRpmBurst > 0 {
			us.tokens = float64(s.cfg.userRpmBurst)
		} else {
			us.tokens = math.MaxFloat64
		}
		us.lastRefill = s.now()
		return
	}
	rate := float64(s.cfg.userRpmLimit) / 60.0
	elapsed := s.now().Sub(us.lastRefill).Seconds()
	capacity := float64(s.cfg.userRpmBurst)
	if capacity <= 0 {
		capacity = 1.0
	}
	us.tokens = math.Min(capacity, us.tokens+elapsed*rate)
	us.lastRefill = s.now()
}

func (s *scheduler) getUserStateLocked(id string) *userState {
	if id == "" {
		return nil
	}
	if us, ok := s.users[id]; ok {
		return us
	}
	if len(s.users) >= 10000 {
		s.evictLRULocked()
	}
	us := &userState{
		tokens:     float64(s.cfg.userRpmBurst),
		lastRefill: s.now(),
		lastSeen:   s.now(),
	}
	if s.cfg.userRpmBurst <= 0 {
		us.tokens = 1.0
	}
	s.users[id] = us
	return us
}

func (s *scheduler) evictIdleLocked() {
	s.evictLRULocked()
}

func (s *scheduler) evictLRULocked() {
	type candidate struct {
		id   string
		seen time.Time
	}
	var candidates []candidate
	for id, us := range s.users {
		if us.active == 0 && us.queued == 0 {
			candidates = append(candidates, candidate{id, us.lastSeen})
		}
	}
	if len(candidates) == 0 {
		return
	}
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].seen.Before(candidates[j].seen)
	})
	toEvict := len(candidates) / 2
	if toEvict < 1 {
		toEvict = 1
	}
	for i := 0; i < toEvict && i < len(candidates); i++ {
		delete(s.users, candidates[i].id)
	}
}

func (s *scheduler) circuitOpenLocked() bool {
	if s.cfg.circuitFailThreshold <= 0 {
		return false
	}
	if s.circuitState == circuitOpen {
		if s.now().After(s.circuitOpenedAt.Add(s.cfg.circuitCooldown)) {
			s.circuitState = circuitHalfOpen
			return false
		}
		return true
	}
	return false
}

func (s *scheduler) cooldownActiveLocked() bool {
	return s.now().Before(s.cooldownUntil)
}

func (s *scheduler) RecordSuccess() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.consecutiveFails = 0
	s.circuitState = circuitClosed
}

func (s *scheduler) RecordFailure(status int, retryAfter time.Duration) {
	if !isCircuitFailure(status) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.consecutiveFails++
	if s.cfg.circuitFailThreshold > 0 && s.consecutiveFails >= s.cfg.circuitFailThreshold {
		s.circuitState = circuitOpen
		s.circuitOpenedAt = s.now()
		if retryAfter > s.cfg.circuitCooldown {
			s.cfg.circuitCooldown = retryAfter
		}
	}
	if retryAfter > 0 {
		if s.now().Add(retryAfter).After(s.cooldownUntil) {
			s.cooldownUntil = s.now().Add(retryAfter)
		}
	}
}

func isCircuitFailure(status int) bool {
	return status == 0 || status == 403 || status == 429 || status >= 500
}

func (s *scheduler) CooldownRemaining() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.now().Before(s.cooldownUntil) {
		return s.cooldownUntil.Sub(s.now())
	}
	if s.circuitState == circuitOpen {
		rem := s.circuitOpenedAt.Add(s.cfg.circuitCooldown).Sub(s.now())
		if rem > 0 {
			return rem
		}
	}
	return 0
}

func (s *scheduler) CircuitState() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.circuitOpenLocked()
	return s.circuitState.String()
}

func (s *scheduler) warnMissingClientID() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.now().Sub(s.lastClientIDWarn) < time.Minute {
		return
	}
	s.lastClientIDWarn = s.now()
	log.Println("WARNING: request without X-Client-Id header; per-user limits not applied")
}

func validateClientID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 {
		return ""
	}
	for _, r := range id {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	return id
}

func (s *scheduler) Stats() (queueDepth, activeSlots, userCount int, circuit string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.queue), s.activeSlot, len(s.users), s.circuitState.String()
}

func (s *scheduler) Shutdown() {
	s.Stop()
}
