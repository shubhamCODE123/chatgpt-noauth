package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type jsKind uint8

const (
	kindUndefined jsKind = iota
	kindNull
	kindNullValue
	kindBool
	kindNumber
	kindString
	kindArray
	kindObject
	kindFunc
	kindOpaque
)

type jsArray struct {
	a []jsValue
}

type jsObject struct {
	keys []any
	vals map[any]jsValue
}

func newJSObject() *jsObject {
	return &jsObject{vals: make(map[any]jsValue)}
}

func (o *jsObject) get(k any) (jsValue, bool) {
	if o == nil {
		return jsUndefined(), false
	}
	v, ok := o.vals[k]
	return v, ok
}

func (o *jsObject) set(k any, v jsValue) {
	if o == nil {
		return
	}
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
}

type jsFunc struct {
	call func(args []jsValue) (jsValue, error)
}

type jsValue struct {
	kind  jsKind
	b     bool
	num   float64
	isInt bool
	str   string
	arr   *jsArray
	obj   *jsObject
	fn    *jsFunc
}

func jsUndefined() jsValue { return jsValue{kind: kindUndefined} }
func jsNull() jsValue      { return jsValue{kind: kindNull} }
func jsNone() jsValue      { return jsValue{kind: kindNullValue} }
func jsBool(v bool) jsValue {
	return jsValue{kind: kindBool, b: v}
}
func jsNumber(v float64, isInt bool) jsValue {
	return jsValue{kind: kindNumber, num: v, isInt: isInt}
}
func jsInt(v int) jsValue { return jsValue{kind: kindNumber, num: float64(v), isInt: true} }
func jsString(v string) jsValue {
	return jsValue{kind: kindString, str: v}
}
func jsArrayValue(a []jsValue) jsValue {
	return jsValue{kind: kindArray, arr: &jsArray{a: a}}
}
func jsObjectValue(o *jsObject) jsValue {
	return jsValue{kind: kindObject, obj: o}
}
func jsFuncValue(fn func(args []jsValue) (jsValue, error)) jsValue {
	return jsValue{kind: kindFunc, fn: &jsFunc{call: fn}}
}
func jsOpaque(v string) jsValue { return jsValue{kind: kindOpaque, str: v} }

var (
	jsUndefinedKey = new(int)
	jsNullKey      = new(int)
	jsNoneKey      = new(int)
)

func keyForValue(v jsValue) any {
	switch v.kind {
	case kindString:
		return v.str
	case kindNumber:
		return v.num
	case kindBool:
		if v.b {
			return float64(1)
		}
		return float64(0)
	case kindUndefined:
		return jsUndefinedKey
	case kindNull:
		return jsNullKey
	case kindNullValue:
		return jsNoneKey
	case kindArray:
		if v.arr == nil {
			return (*jsArray)(nil)
		}
		return v.arr
	case kindObject:
		return v.obj
	case kindFunc:
		return v.fn
	case kindOpaque:
		return "opaque:" + v.str
	default:
		return v.str
	}
}

func decodeUTF8Replace(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	return strings.ToValidUTF8(string(b), "\uFFFD")
}

func b64DecodeLenient(s string) ([]byte, error) {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '+' || r == '/' {
			b.WriteRune(r)
		}
	}
	clean := b.String()
	if len(clean)%4 == 1 {
		return nil, fmt.Errorf("invalid base64 length")
	}
	return base64.RawStdEncoding.DecodeString(clean)
}

func xorCipher(data, key string) (string, error) {
	keyRunes := []rune(key)
	if len(keyRunes) == 0 {
		return "", fmt.Errorf("empty XOR key")
	}
	out := []rune(data)
	for i, c := range out {
		out[i] = c ^ keyRunes[i%len(keyRunes)]
	}
	for _, c := range out {
		if c > utf8.MaxRune || (c >= 0xD800 && c <= 0xDFFF) {
			return string(out), nil
		}
	}
	return string(out), nil
}

func parseJSJSON(data []byte) (jsValue, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := parseJSValueDec(dec)
	if err != nil {
		return jsUndefined(), err
	}
	return v, nil
}

func parseJSValueDec(dec *json.Decoder) (jsValue, error) {
	tok, err := dec.Token()
	if err != nil {
		return jsUndefined(), err
	}
	return parseJSToken(dec, tok)
}

func parseJSToken(dec *json.Decoder, tok json.Token) (jsValue, error) {
	switch t := tok.(type) {
	case nil:
		return jsNone(), nil
	case bool:
		return jsBool(t), nil
	case string:
		return jsString(t), nil
	case json.Number:
		f, err := strconv.ParseFloat(t.String(), 64)
		if err != nil {
			return jsUndefined(), err
		}
		isInt := !strings.ContainsAny(t.String(), ".eE")
		return jsNumber(f, isInt), nil
	case float64:
		return jsNumber(t, true), nil
	case json.Delim:
		switch t {
		case '[':
			arr := &jsArray{}
			for dec.More() {
				v, err := parseJSValueDec(dec)
				if err != nil {
					return jsUndefined(), err
				}
				arr.a = append(arr.a, v)
			}
			if _, err := dec.Token(); err != nil {
				return jsUndefined(), err
			}
			return jsArrayValue(arr.a), nil
		case '{':
			obj := newJSObject()
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return jsUndefined(), err
				}
				key, ok := keyTok.(string)
				if !ok {
					key = fmt.Sprint(keyTok)
				}
				v, err := parseJSValueDec(dec)
				if err != nil {
					return jsUndefined(), err
				}
				obj.set(key, v)
			}
			if _, err := dec.Token(); err != nil {
				return jsUndefined(), err
			}
			return jsObjectValue(obj), nil
		default:
			return jsUndefined(), fmt.Errorf("unexpected JSON delimiter %v", t)
		}
	default:
		return jsUndefined(), fmt.Errorf("unexpected JSON token %T", tok)
	}
}

func formatPythonFloat(v float64, jsonMode bool) string {
	if math.IsNaN(v) {
		if jsonMode {
			return "NaN"
		}
		return "nan"
	}
	if math.IsInf(v, 1) {
		if jsonMode {
			return "Infinity"
		}
		return "inf"
	}
	if math.IsInf(v, -1) {
		if jsonMode {
			return "-Infinity"
		}
		return "-inf"
	}
	if v == 0 {
		if math.Signbit(v) {
			return "-0.0"
		}
		return "0.0"
	}
	abs := math.Abs(v)
	if abs >= 1e16 || abs < 1e-4 {
		return strconv.FormatFloat(v, 'e', -1, 64)
	}
	s := strconv.FormatFloat(v, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

func jsToStr(v jsValue) string {
	switch v.kind {
	case kindUndefined, kindNullValue:
		return "undefined"
	case kindNull:
		return "null"
	case kindBool:
		if v.b {
			return "true"
		}
		return "false"
	case kindNumber:
		if v.isInt {
			return strconv.FormatFloat(v.num, 'f', 0, 64)
		}
		if math.IsNaN(v.num) || math.IsInf(v.num, 0) {
			return formatPythonFloat(v.num, false)
		}
		if math.Trunc(v.num) == v.num && math.Abs(v.num) < 1e21 {
			return strconv.FormatFloat(v.num, 'f', 0, 64)
		}
		return formatPythonFloat(v.num, false)
	case kindString:
		return v.str
	case kindArray, kindObject:
		s, err := pyJSONStringify(v)
		if err == nil {
			return s
		}
		return ""
	case kindFunc:
		return "function"
	case kindOpaque:
		return v.str
	default:
		return ""
	}
}

func jsToNum(v jsValue) float64 {
	switch v.kind {
	case kindUndefined, kindNull, kindNullValue, kindArray, kindObject, kindFunc, kindOpaque:
		return 0
	case kindBool:
		if v.b {
			return 1
		}
		return 0
	case kindNumber:
		return v.num
	case kindString:
		s := strings.TrimSpace(v.str)
		if s == "" {
			return 0
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0
		}
		return f
	default:
		return 0
	}
}

func jsStrictEq(a, b jsValue) bool {
	aNullish := a.kind == kindUndefined || a.kind == kindNullValue
	bNullish := b.kind == kindUndefined || b.kind == kindNullValue
	if aNullish || bNullish {
		return aNullish && bNullish
	}
	if a.kind == kindNull || b.kind == kindNull {
		return a.kind == kindNull && b.kind == kindNull
	}
	if a.kind == kindBool || b.kind == kindBool {
		return a.kind == kindBool && b.kind == kindBool && a.b == b.b
	}
	if a.kind == kindNumber || b.kind == kindNumber {
		return a.kind == kindNumber && b.kind == kindNumber && a.num == b.num
	}
	if a.kind == kindString || b.kind == kindString {
		return a.kind == kindString && b.kind == kindString && a.str == b.str
	}
	if a.kind == kindFunc || b.kind == kindFunc {
		return a.kind == kindFunc && b.kind == kindFunc && a.fn == b.fn
	}
	if a.kind == kindOpaque || b.kind == kindOpaque {
		return a.kind == kindOpaque && b.kind == kindOpaque && a.str == b.str
	}
	return pyEqual(a, b)
}

func pyEqual(a, b jsValue) bool {
	if a.kind == kindBool && b.kind == kindNumber {
		if a.b {
			return b.num == 1
		}
		return b.num == 0
	}
	if b.kind == kindBool && a.kind == kindNumber {
		if b.b {
			return a.num == 1
		}
		return a.num == 0
	}
	if a.kind != b.kind {
		return false
	}
	switch a.kind {
	case kindUndefined:
		return true
	case kindNull:
		return true
	case kindBool:
		return a.b == b.b
	case kindNumber:
		return a.num == b.num
	case kindString:
		return a.str == b.str
	case kindFunc:
		return a.fn == b.fn
	case kindOpaque:
		return a.str == b.str
	case kindArray:
		if a.arr == nil || b.arr == nil {
			return a.arr == b.arr
		}
		if len(a.arr.a) != len(b.arr.a) {
			return false
		}
		for i := range a.arr.a {
			if !pyEqual(a.arr.a[i], b.arr.a[i]) {
				return false
			}
		}
		return true
	case kindObject:
		if a.obj == nil || b.obj == nil {
			return a.obj == b.obj
		}
		if len(a.obj.vals) != len(b.obj.vals) {
			return false
		}
		for k, av := range a.obj.vals {
			bv, ok := b.obj.vals[k]
			if !ok || !pyEqual(av, bv) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func jsAdd(a, b jsValue) jsValue {
	if a.kind == kindNumber && b.kind == kindNumber {
		return jsNumber(a.num+b.num, a.isInt && b.isInt)
	}
	return jsString(jsToStr(a) + jsToStr(b))
}

func jsLessThan(a, b jsValue) bool {
	if a.kind == kindString && b.kind == kindString {
		return a.str < b.str
	}
	if a.kind == kindString {
		af, err := strconv.ParseFloat(strings.TrimSpace(a.str), 64)
		if err != nil {
			return false
		}
		return af < jsToNum(b)
	}
	if b.kind == kindString {
		bf, err := strconv.ParseFloat(strings.TrimSpace(b.str), 64)
		if err != nil {
			return false
		}
		return jsToNum(a) < bf
	}
	return jsToNum(a) < jsToNum(b)
}

func escapePyJSONString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else if r > 0x7e {
				if r <= 0xFFFF {
					fmt.Fprintf(&b, `\u%04x`, r)
				} else {
					r -= 0x10000
					hi := 0xD800 + (r >> 10)
					lo := 0xDC00 + (r & 0x3FF)
					fmt.Fprintf(&b, `\u%04x\u%04x`, hi, lo)
				}
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func pyJSONKey(k any) (string, error) {
	switch t := k.(type) {
	case string:
		return t, nil
	case float64:
		if math.Trunc(t) == t && !strings.Contains(fmt.Sprint(t), ".") {
			return strconv.FormatFloat(t, 'f', 0, 64), nil
		}
		return formatPythonFloat(t, true), nil
	case bool:
		if t {
			return "true", nil
		}
		return "false", nil
	case *int:
		return "null", nil
	default:
		return fmt.Sprint(t), nil
	}
}

func pyJSONStringify(v jsValue) (string, error) {
	switch v.kind {
	case kindUndefined:
		return escapePyJSONString("undefined"), nil
	case kindNull:
		return escapePyJSONString("null"), nil
	case kindNullValue:
		return "null", nil
	case kindBool:
		if v.b {
			return "true", nil
		}
		return "false", nil
	case kindNumber:
		if v.isInt {
			return strconv.FormatFloat(v.num, 'f', 0, 64), nil
		}
		return formatPythonFloat(v.num, true), nil
	case kindString:
		return escapePyJSONString(v.str), nil
	case kindFunc, kindOpaque:
		return escapePyJSONString(jsToStr(v)), nil
	case kindArray:
		if v.arr == nil {
			return "[]", nil
		}
		var b strings.Builder
		b.WriteByte('[')
		for i, item := range v.arr.a {
			if i > 0 {
				b.WriteString(", ")
			}
			s, err := pyJSONStringify(item)
			if err != nil {
				return "", err
			}
			b.WriteString(s)
		}
		b.WriteByte(']')
		return b.String(), nil
	case kindObject:
		if v.obj == nil {
			return "{}", nil
		}
		var b strings.Builder
		b.WriteByte('{')
		for i, k := range v.obj.keys {
			if i > 0 {
				b.WriteString(", ")
			}
			keyStr, err := pyJSONKey(k)
			if err != nil {
				return "", err
			}
			b.WriteString(escapePyJSONString(keyStr))
			b.WriteString(": ")
			val := v.obj.vals[k]
			s, err := pyJSONStringify(val)
			if err != nil {
				return "", err
			}
			b.WriteString(s)
		}
		b.WriteByte('}')
		return b.String(), nil
	default:
		return "null", nil
	}
}

var turnstileRandomFloat = rand.Float64

type turnstileVM struct {
	regs       *jsObject
	resolved   string
	resolvedOK bool
	rejected   string
	rejectedOK bool
	opCount    int
	start      time.Time

	scriptSrcs []string
	reqToken   string
	userAgent  string
}

func newTurnstileVM(program jsValue, requirementsToken, userAgent string, scriptSrcs []string) *turnstileVM {
	vm := &turnstileVM{
		regs:       newJSObject(),
		start:      time.Now(),
		scriptSrcs: append([]string(nil), scriptSrcs...),
		reqToken:   requirementsToken,
		userAgent:  userAgent,
	}
	set := func(n int, v jsValue) { vm.regs.set(float64(n), v) }
	set(0, jsFuncValue(vm.op0Reenter))
	set(1, jsFuncValue(vm.op1Xor))
	set(2, jsFuncValue(vm.op2Set))
	set(3, jsFuncValue(vm.op3Resolve))
	set(4, jsFuncValue(vm.op4Reject))
	set(5, jsFuncValue(vm.op5Append))
	set(6, jsFuncValue(vm.op6Index))
	set(7, jsFuncValue(vm.op7Call))
	set(8, jsFuncValue(vm.op8Copy))
	set(10, vm.makeWindow())
	set(11, jsFuncValue(vm.op11FindScript))
	set(12, jsFuncValue(vm.op12ExposeMap))
	set(13, jsFuncValue(vm.op13CallCatch))
	set(14, jsFuncValue(vm.op14JSONParse))
	set(15, jsFuncValue(vm.op15JSONStringify))
	set(16, jsString(requirementsToken))
	set(17, jsFuncValue(vm.op17AsyncCall))
	set(18, jsFuncValue(vm.op18B64Decode))
	set(19, jsFuncValue(vm.op19B64Encode))
	set(20, jsFuncValue(vm.op20CondCall))
	set(21, jsFuncValue(vm.op21CondDelta))
	set(22, jsFuncValue(vm.op22Subprogram))
	set(23, jsFuncValue(vm.op23CallIfDefined))
	set(24, jsFuncValue(vm.op24Bind))
	set(25, jsFuncValue(vm.noop))
	set(26, jsFuncValue(vm.noop))
	set(27, jsFuncValue(vm.op27Remove))
	set(28, jsFuncValue(vm.noop))
	set(29, jsFuncValue(vm.op29LessThan))
	set(30, jsFuncValue(vm.op30Closure))
	set(33, jsFuncValue(vm.op33Multiply))
	set(34, jsFuncValue(vm.op34Await))
	set(35, jsFuncValue(vm.op35Divide))
	set(9, program)
	return vm
}

func makeJSObj(entries ...any) *jsObject {
	o := newJSObject()
	for i := 0; i+1 < len(entries); i += 2 {
		key, ok := entries[i].(string)
		if !ok {
			key = fmt.Sprint(entries[i])
		}
		val, ok := entries[i+1].(jsValue)
		if !ok {
			val = jsUndefined()
		}
		o.set(key, val)
	}
	return o
}

func (vm *turnstileVM) makeWindow() jsValue {
	body := makeJSObj(
		"appendChild", jsFuncValue(func(args []jsValue) (jsValue, error) { return jsNone(), nil }),
		"removeChild", jsFuncValue(func(args []jsValue) (jsValue, error) { return jsNone(), nil }),
	)
	elemCalls := uint64(0)
	document := makeJSObj(
		"location", jsString("https://chatgpt.com/backend-api/sentinel/frame.html?sv=20260810913b"),
		"visibilityState", jsString("visible"),
		"body", jsObjectValue(body),
		"createElement", jsFuncValue(func(args []jsValue) (jsValue, error) {
			elemCalls++
			return jsOpaque(fmt.Sprintf(
				"<turnstile_vm.TurnstileVM._make_window.<locals>.Element object at 0x%016X>",
				uint64(0x0000019D00000000)+elemCalls,
			)), nil
		}),
	)
	navigator := makeJSObj(
		"userAgent", jsString(vm.userAgent),
		"language", jsString("en-US"),
		"languages", jsArrayValue([]jsValue{jsString("en-US")}),
		"vendor", jsString("Google Inc."),
		"platform", jsString("Linux x86_64"),
		"deviceMemory", jsInt(16),
		"maxTouchPoints", jsInt(0),
		"hardwareConcurrency", jsInt(8),
		"cookieEnabled", jsBool(true),
	)
	localStorage := makeJSObj(
		"STATSIG_LOCAL_STORAGE_INTERNAL_STORE_V4", jsString("{}"),
		"STATSIG_LOCAL_STORAGE_STABLE_ID", jsString(""),
		"client-correlated-secret", jsString(""),
		"oai/apps/capExpiresAt", jsString(""),
		"oai-did", jsString(""),
		"STATSIG_LOCAL_STORAGE_LOGGING_REQUEST", jsString(""),
		"UiState.isNavigationCollapsed.1", jsString(""),
		"setItem", jsFuncValue(func(args []jsValue) (jsValue, error) { return jsNone(), nil }),
	)
	screen := makeJSObj(
		"width", jsInt(1600),
		"height", jsInt(900),
		"availWidth", jsInt(1600),
		"availHeight", jsInt(900),
		"availLeft", jsInt(0),
		"availTop", jsInt(0),
		"colorDepth", jsInt(24),
		"pixelDepth", jsInt(24),
	)
	history := makeJSObj("length", jsInt(2))
	performance := jsString("<class 'turnstile_vm.TurnstileVM._make_window.<locals>.Performance'>")
	mathObj := makeJSObj(
		"random", jsFuncValue(func(args []jsValue) (jsValue, error) {
			return jsNumber(turnstileRandomFloat(), false), nil
		}),
	)
	objectObj := makeJSObj(
		"create", jsFuncValue(func(args []jsValue) (jsValue, error) {
			return jsObjectValue(newJSObject()), nil
		}),
		"keys", jsFuncValue(func(args []jsValue) (jsValue, error) {
			arg := vm.arg(args, 0)
			if arg.kind != kindObject || arg.obj == nil {
				return jsArrayValue(nil), nil
			}
			out := make([]jsValue, 0, len(arg.obj.keys))
			for _, k := range arg.obj.keys {
				switch t := k.(type) {
				case string:
					out = append(out, jsString(t))
				case float64:
					out = append(out, jsNumber(t, math.Trunc(t) == t))
				case bool:
					out = append(out, jsBool(t))
				default:
					out = append(out, jsString(fmt.Sprint(k)))
				}
			}
			return jsArrayValue(out), nil
		}),
	)
	reflectObj := makeJSObj(
		"set", jsFuncValue(func(args []jsValue) (jsValue, error) {
			if len(args) < 3 {
				return jsUndefined(), fmt.Errorf("Reflect.set requires 3 arguments")
			}
			obj := args[0]
			if obj.kind == kindObject && obj.obj != nil {
				obj.obj.set(keyForValue(args[1]), args[2])
			}
			return jsNone(), nil
		}),
	)
	window := makeJSObj(
		"document", jsObjectValue(document),
		"navigator", jsObjectValue(navigator),
		"localStorage", jsObjectValue(localStorage),
		"screen", jsObjectValue(screen),
		"history", jsObjectValue(history),
		"performance", performance,
		"Math", jsObjectValue(mathObj),
		"Object", jsObjectValue(objectObj),
		"Reflect", jsObjectValue(reflectObj),
	)
	return jsObjectValue(window)
}

func (vm *turnstileVM) arg(args []jsValue, i int) jsValue {
	if i < len(args) {
		return args[i]
	}
	return jsUndefined()
}

func (vm *turnstileVM) getSlot(v jsValue) jsValue {
	got, ok := vm.regs.get(keyForValue(v))
	if !ok {
		return jsUndefined()
	}
	return got
}

func (vm *turnstileVM) setSlot(n jsValue, v jsValue) {
	vm.regs.set(keyForValue(n), v)
}

func (vm *turnstileVM) callHandler(fn jsValue, args []jsValue) (jsValue, error) {
	if fn.kind != kindFunc || fn.fn == nil || fn.fn.call == nil {
		return jsNone(), nil
	}
	return fn.fn.call(args)
}

func (vm *turnstileVM) run() {
	for !vm.resolvedOK && !vm.rejectedOK {
		qv := vm.getSlot(jsInt(9))
		if qv.kind != kindArray || qv.arr == nil || len(qv.arr.a) == 0 {
			break
		}
		queue := qv.arr
		op := queue.a[0]
		queue.a = queue.a[1:]
		if op.kind != kindArray || op.arr == nil || len(op.arr.a) == 0 {
			continue
		}
		code := op.arr.a[0]
		args := op.arr.a[1:]
		vm.opCount++
		handler, ok := vm.regs.get(keyForValue(code))
		if !ok || handler.kind != kindFunc || handler.fn == nil || handler.fn.call == nil {
			continue
		}
		if _, err := handler.fn.call(args); err != nil {
			if !vm.rejectedOK && !vm.resolvedOK {
				vm.rejectedOK = true
				vm.rejected = fmt.Sprintf("op %s failed: %v", jsToStr(code), err)
			}
			return
		}
	}
}

func (vm *turnstileVM) noop(args []jsValue) (jsValue, error) { return jsNone(), nil }

func (vm *turnstileVM) op0Reenter(args []jsValue) (jsValue, error) {
	dx := jsToStr(vm.arg(args, 0))
	raw, err := b64DecodeLenient(dx)
	if err != nil {
		return jsUndefined(), err
	}
	decoded, err := xorCipher(decodeUTF8Replace(raw), jsToStr(vm.getSlot(jsInt(16))))
	if err != nil {
		return jsUndefined(), err
	}
	program, err := parseJSJSON([]byte(decoded))
	if err != nil {
		return jsUndefined(), err
	}
	if program.kind == kindArray {
		vm.setSlot(jsInt(9), program)
	}
	return jsNone(), nil
}

func (vm *turnstileVM) op1Xor(args []jsValue) (jsValue, error) {
	n, e := vm.arg(args, 0), vm.arg(args, 1)
	cur := jsToStr(vm.getSlot(n))
	key := jsToStr(vm.getSlot(e))
	out, err := xorCipher(cur, key)
	if err != nil {
		return jsUndefined(), err
	}
	vm.setSlot(n, jsString(out))
	return jsNone(), nil
}

func (vm *turnstileVM) op2Set(args []jsValue) (jsValue, error) {
	vm.setSlot(vm.arg(args, 0), vm.arg(args, 1))
	return jsNone(), nil
}

func (vm *turnstileVM) op3Resolve(args []jsValue) (jsValue, error) {
	if !vm.resolvedOK && !vm.rejectedOK {
		vm.resolved = jsToStr(vm.arg(args, 0))
		vm.resolvedOK = true
	}
	return jsNone(), nil
}

func (vm *turnstileVM) op4Reject(args []jsValue) (jsValue, error) {
	if !vm.resolvedOK && !vm.rejectedOK {
		vm.rejected = jsToStr(vm.arg(args, 0))
		vm.rejectedOK = true
	}
	return jsNone(), nil
}

func (vm *turnstileVM) op5Append(args []jsValue) (jsValue, error) {
	n, e := vm.arg(args, 0), vm.arg(args, 1)
	cur := vm.getSlot(n)
	val := vm.getSlot(e)
	if cur.kind == kindArray && cur.arr != nil {
		cur.arr.a = append(cur.arr.a, val)
	} else {
		vm.setSlot(n, jsAdd(cur, val))
	}
	return jsNone(), nil
}

func (vm *turnstileVM) op6Index(args []jsValue) (jsValue, error) {
	n, e, r := vm.arg(args, 0), vm.arg(args, 1), vm.arg(args, 2)
	obj := vm.getSlot(e)
	key := vm.getSlot(r)
	switch obj.kind {
	case kindObject:
		if obj.obj != nil {
			if v, ok := obj.obj.get(jsToStr(key)); ok {
				vm.setSlot(n, v)
				return jsNone(), nil
			}
		}
		vm.setSlot(n, jsUndefined())
	case kindArray:
		if obj.arr != nil {
			f := jsToNum(key)
			if math.IsNaN(f) || math.IsInf(f, 0) {
				vm.setSlot(n, jsUndefined())
				return jsNone(), nil
			}
			idx := int(math.Trunc(f))
			if idx < 0 {
				idx += len(obj.arr.a)
			}
			if idx >= 0 && idx < len(obj.arr.a) {
				vm.setSlot(n, obj.arr.a[idx])
				return jsNone(), nil
			}
		}
		vm.setSlot(n, jsUndefined())
	case kindString:
		f := jsToNum(key)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			vm.setSlot(n, jsUndefined())
			return jsNone(), nil
		}
		idx := int(math.Trunc(f))
		runes := []rune(obj.str)
		if idx < 0 {
			idx += len(runes)
		}
		if idx >= 0 && idx < len(runes) {
			vm.setSlot(n, jsString(string(runes[idx])))
			return jsNone(), nil
		}
		vm.setSlot(n, jsUndefined())
	default:
		vm.setSlot(n, jsUndefined())
	}
	return jsNone(), nil
}

func (vm *turnstileVM) op7Call(args []jsValue) (jsValue, error) {
	n := vm.arg(args, 0)
	fn := vm.getSlot(n)
	evalArgs := make([]jsValue, 0, len(args)-1)
	for _, a := range args[1:] {
		evalArgs = append(evalArgs, vm.getSlot(a))
	}
	if fn.kind == kindFunc && fn.fn != nil && fn.fn.call != nil {
		if _, err := fn.fn.call(evalArgs); err != nil {
			return jsUndefined(), err
		}
	}
	return jsNone(), nil
}

func (vm *turnstileVM) op8Copy(args []jsValue) (jsValue, error) {
	n, e := vm.arg(args, 0), vm.arg(args, 1)
	vm.setSlot(n, vm.getSlot(e))
	return jsNone(), nil
}

func findClosingParen(pattern string, open int) int {
	depth := 0
	inClass := false
	escaped := false
	for i := open; i < len(pattern); i++ {
		c := pattern[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' {
			escaped = true
			continue
		}
		if c == '[' {
			inClass = true
			continue
		}
		if c == ']' && inClass {
			inClass = false
			continue
		}
		if inClass {
			continue
		}
		if c == '(' {
			depth++
		} else if c == ')' {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func findJSRegexMatch(pattern, src string) (string, bool, error) {
	if loc := strings.Index(pattern, "(?="); loc >= 0 {
		closePos := findClosingParen(pattern, loc)
		if closePos == len(pattern)-1 {
			base := pattern[:loc]
			lookahead := pattern[loc+3 : closePos]
			re, err := regexp.Compile("(?s:(" + base + "))(?:" + lookahead + ")")
			if err != nil {
				return "", false, err
			}
			idx := re.FindStringSubmatchIndex(src)
			if len(idx) >= 4 && idx[2] >= 0 && idx[3] >= idx[2] {
				return src[idx[2]:idx[3]], true, nil
			}
			return "", false, nil
		}
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", false, err
	}
	loc := re.FindStringIndex(src)
	if loc == nil {
		return "", false, nil
	}
	return src[loc[0]:loc[1]], true, nil
}

func (vm *turnstileVM) op11FindScript(args []jsValue) (jsValue, error) {
	n, e := vm.arg(args, 0), vm.arg(args, 1)
	pattern := vm.getSlot(e)
	if pattern.kind == kindString {
		for _, src := range vm.scriptSrcs {
			matched, ok, err := findJSRegexMatch(pattern.str, src)
			if err != nil {
				return jsUndefined(), fmt.Errorf("compile script regex %q: %w", pattern.str, err)
			}
			if ok {
				vm.setSlot(n, jsString(matched))
				return jsNone(), nil
			}
		}
	}
	vm.setSlot(n, jsNull())
	return jsNone(), nil
}

func (vm *turnstileVM) op12ExposeMap(args []jsValue) (jsValue, error) {
	n := vm.arg(args, 0)
	vm.setSlot(n, jsObjectValue(vm.regs))
	return jsNone(), nil
}

func (vm *turnstileVM) op13CallCatch(args []jsValue) (jsValue, error) {
	n, e := vm.arg(args, 0), vm.arg(args, 1)
	fn := vm.getSlot(e)
	res, err := vm.callHandler(fn, args[2:])
	if err != nil {
		vm.setSlot(n, jsString(err.Error()))
	} else {
		vm.setSlot(n, res)
	}
	return jsNone(), nil
}

func (vm *turnstileVM) op14JSONParse(args []jsValue) (jsValue, error) {
	n, e := vm.arg(args, 0), vm.arg(args, 1)
	v, err := parseJSJSON([]byte(jsToStr(vm.getSlot(e))))
	if err != nil {
		vm.setSlot(n, jsUndefined())
	} else {
		vm.setSlot(n, v)
	}
	return jsNone(), nil
}

func (vm *turnstileVM) op15JSONStringify(args []jsValue) (jsValue, error) {
	n, e := vm.arg(args, 0), vm.arg(args, 1)
	s, err := pyJSONStringify(vm.getSlot(e))
	if err != nil {
		return jsUndefined(), err
	}
	vm.setSlot(n, jsString(s))
	return jsNone(), nil
}

func (vm *turnstileVM) op17AsyncCall(args []jsValue) (jsValue, error) {
	n, e := vm.arg(args, 0), vm.arg(args, 1)
	fn := vm.getSlot(e)
	evalArgs := make([]jsValue, 0, len(args)-2)
	for _, a := range args[2:] {
		evalArgs = append(evalArgs, vm.getSlot(a))
	}
	res, err := vm.callHandler(fn, evalArgs)
	if err != nil {
		vm.setSlot(n, jsString(err.Error()))
	} else {
		vm.setSlot(n, res)
	}
	return jsNone(), nil
}

func (vm *turnstileVM) op18B64Decode(args []jsValue) (jsValue, error) {
	n := vm.arg(args, 0)
	raw, err := b64DecodeLenient(jsToStr(vm.getSlot(n)))
	if err != nil {
		vm.setSlot(n, jsString(""))
	} else {
		vm.setSlot(n, jsString(decodeUTF8Replace(raw)))
	}
	return jsNone(), nil
}

func (vm *turnstileVM) op19B64Encode(args []jsValue) (jsValue, error) {
	n := vm.arg(args, 0)
	vm.setSlot(n, jsString(base64.StdEncoding.EncodeToString([]byte(jsToStr(vm.getSlot(n))))))
	return jsNone(), nil
}

func (vm *turnstileVM) op20CondCall(args []jsValue) (jsValue, error) {
	n, e, r := vm.arg(args, 0), vm.arg(args, 1), vm.arg(args, 2)
	if jsStrictEq(vm.getSlot(n), vm.getSlot(e)) {
		fn := vm.getSlot(r)
		if _, err := vm.callHandler(fn, args[3:]); err != nil {
			return jsUndefined(), err
		}
	}
	return jsNone(), nil
}

func (vm *turnstileVM) op21CondDelta(args []jsValue) (jsValue, error) {
	n, e, r, o := vm.arg(args, 0), vm.arg(args, 1), vm.arg(args, 2), vm.arg(args, 3)
	if math.Abs(jsToNum(vm.getSlot(n))-jsToNum(vm.getSlot(e))) > jsToNum(vm.getSlot(r)) {
		fn := vm.getSlot(o)
		if _, err := vm.callHandler(fn, args[4:]); err != nil {
			return jsUndefined(), err
		}
	}
	return jsNone(), nil
}

func (vm *turnstileVM) op22Subprogram(args []jsValue) (jsValue, error) {
	n, sub := vm.arg(args, 0), vm.arg(args, 1)
	saved := vm.getSlot(jsInt(9))
	if sub.kind == kindArray && sub.arr != nil {
		buf := make([]jsValue, len(sub.arr.a))
		copy(buf, sub.arr.a)
		vm.setSlot(jsInt(9), jsArrayValue(buf))
	} else {
		vm.setSlot(jsInt(9), jsArrayValue(nil))
	}
	vm.run()
	vm.setSlot(n, jsString("undefined"))
	if saved.kind == kindArray {
		vm.setSlot(jsInt(9), saved)
	} else {
		vm.setSlot(jsInt(9), jsArrayValue(nil))
	}
	return jsNone(), nil
}

func (vm *turnstileVM) op23CallIfDefined(args []jsValue) (jsValue, error) {
	n, e := vm.arg(args, 0), vm.arg(args, 1)
	if vm.getSlot(n).kind != kindUndefined {
		fn := vm.getSlot(e)
		if _, err := vm.callHandler(fn, args[2:]); err != nil {
			return jsUndefined(), err
		}
	}
	return jsNone(), nil
}

func (vm *turnstileVM) op24Bind(args []jsValue) (jsValue, error) {
	n, e, r := vm.arg(args, 0), vm.arg(args, 1), vm.arg(args, 2)
	obj := vm.getSlot(e)
	key := vm.getSlot(r)
	if obj.kind == kindObject && obj.obj != nil {
		if v, ok := obj.obj.get(jsToStr(key)); ok {
			vm.setSlot(n, v)
		} else {
			vm.setSlot(n, jsUndefined())
		}
	} else {
		vm.setSlot(n, jsString(jsToStr(obj)+"."+jsToStr(key)))
	}
	return jsNone(), nil
}

func (vm *turnstileVM) op27Remove(args []jsValue) (jsValue, error) {
	n, e := vm.arg(args, 0), vm.arg(args, 1)
	cur := vm.getSlot(n)
	val := vm.getSlot(e)
	if cur.kind == kindArray && cur.arr != nil {
		for i, item := range cur.arr.a {
			if pyEqual(item, val) {
				cur.arr.a = append(cur.arr.a[:i], cur.arr.a[i+1:]...)
				break
			}
		}
	} else {
		vm.setSlot(n, jsNumber(jsToNum(cur)-jsToNum(val), false))
	}
	return jsNone(), nil
}

func (vm *turnstileVM) op29LessThan(args []jsValue) (jsValue, error) {
	n, e, r := vm.arg(args, 0), vm.arg(args, 1), vm.arg(args, 2)
	vm.setSlot(n, jsBool(jsLessThan(vm.getSlot(e), vm.getSlot(r))))
	return jsNone(), nil
}

func (vm *turnstileVM) op30Closure(args []jsValue) (jsValue, error) {
	n, e := vm.arg(args, 0), vm.arg(args, 1)
	_ = vm.arg(args, 2)
	rest := args[3:]
	hasBind := len(rest) > 0 && rest[0].kind == kindArray
	var bindSlots []jsValue
	body := rest
	if hasBind {
		if rest[0].arr != nil {
			bindSlots = append([]jsValue(nil), rest[0].arr.a...)
		}
		body = rest[1:]
	}
	bodyCopy := append([]jsValue(nil), body...)
	closure := jsFuncValue(func(callArgs []jsValue) (jsValue, error) {
		saved := vm.getSlot(jsInt(9))
		for i := 0; i < len(bindSlots) && i < len(callArgs); i++ {
			vm.setSlot(bindSlots[i], callArgs[i])
		}
		vm.setSlot(jsInt(9), jsArrayValue(append([]jsValue(nil), bodyCopy...)))
		vm.run()
		result := vm.getSlot(e)
		if saved.kind == kindArray {
			vm.setSlot(jsInt(9), saved)
		} else {
			vm.setSlot(jsInt(9), jsArrayValue(nil))
		}
		return result, nil
	})
	vm.setSlot(n, closure)
	return jsNone(), nil
}

func (vm *turnstileVM) op33Multiply(args []jsValue) (jsValue, error) {
	n, e, r := vm.arg(args, 0), vm.arg(args, 1), vm.arg(args, 2)
	vm.setSlot(n, jsNumber(jsToNum(vm.getSlot(e))*jsToNum(vm.getSlot(r)), false))
	return jsNone(), nil
}

func (vm *turnstileVM) op34Await(args []jsValue) (jsValue, error) {
	n, e := vm.arg(args, 0), vm.arg(args, 1)
	vm.setSlot(n, vm.getSlot(e))
	return jsNone(), nil
}

func (vm *turnstileVM) op35Divide(args []jsValue) (jsValue, error) {
	n, e, r := vm.arg(args, 0), vm.arg(args, 1), vm.arg(args, 2)
	divisor := jsToNum(vm.getSlot(r))
	res := 0.0
	if divisor != 0 {
		res = jsToNum(vm.getSlot(e)) / divisor
	}
	vm.setSlot(n, jsNumber(res, false))
	return jsNone(), nil
}

func processTurnstileNew(dx, requirementsToken, userAgent string, scriptSrcs []string) (string, bool) {
	raw, err := b64DecodeLenient(dx)
	if err != nil {
		return "", false
	}
	xored, err := xorCipher(decodeUTF8Replace(raw), requirementsToken)
	if err != nil {
		return "", false
	}
	program, err := parseJSJSON([]byte(xored))
	if err != nil || program.kind != kindArray {
		return "", false
	}
	vm := newTurnstileVM(program, requirementsToken, userAgent, scriptSrcs)
	vm.run()
	if !vm.resolvedOK {
		return "", false
	}
	return base64.StdEncoding.EncodeToString([]byte(vm.resolved)), true
}
