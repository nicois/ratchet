package lab

import (
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strings"
)

// Calc evaluates arithmetic for an agent, so that offsets, sizes and
// conversions are computed rather than worked out in its reasoning (where a
// weak model gets roughly one hex sum in six wrong). Input is one statement
// per line (or separated by ";"): an expression, or `name = expression`,
// whose value later lines can use; `_` is the previous result. Arithmetic is
// exact (rationals); bitwise operators, shifts and % need integers. It runs
// nothing and reads no files.
//
// Syntax (Python's): + - * / // % ** << >> & | ^ (xor) ~ (not),
// parentheses, literals 0x1F 0b101 0o17 1_000 1.5 1e3, and the functions in
// calcFuncs.
func Calc(src string) (string, error) {
	vars := map[string]*big.Rat{}
	var out []string
	n := 0
	for _, raw := range strings.FieldsFunc(src, func(r rune) bool { return r == '\n' || r == ';' }) {
		stmt := strings.TrimSpace(raw)
		if stmt == "" || strings.HasPrefix(stmt, "#") {
			continue
		}
		n++
		if n > maxCalcLines {
			return "", fmt.Errorf("more than %d statements: split the work into several calls", maxCalcLines)
		}
		name, expr := "", stmt
		if m := assignRe.FindStringSubmatch(stmt); m != nil {
			name, expr = m[1], m[2]
		}
		v, err := evalString(expr, vars)
		if err != nil {
			return "", fmt.Errorf("%s: %w", stmt, err)
		}
		vars["_"] = v
		if name != "" {
			vars[name] = v
		}
		out = append(out, stmt+"  =>  "+formatRat(v))
	}
	if len(out) == 0 {
		return "", errors.New("nothing to evaluate")
	}
	return strings.Join(out, "\n"), nil
}

const maxCalcLines = 200

var assignRe = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\s*=\s*([^=].*)$`)

// evalString parses and evaluates one expression with Python's operator
// precedence (lowest first: | ^ & , << >> , + - , * / // % , unary - + ~ ,
// ** right-associative), which is what agents write and what C mostly
// shares; Go's own precedence would silently read `a + b << 2` differently.
func evalString(expr string, vars map[string]*big.Rat) (*big.Rat, error) {
	toks, err := tokenize(expr)
	if err != nil {
		return nil, err
	}
	p := &calcParser{toks: toks, vars: vars}
	v, err := p.binary(0)
	if err != nil {
		return nil, err
	}
	if p.pos < len(p.toks) {
		return nil, fmt.Errorf("unexpected %q", p.toks[p.pos].text)
	}
	return v, nil
}

type tokKind int

const (
	tNum tokKind = iota
	tIdent
	tOp
)

type tok struct {
	kind tokKind
	text string
}

var (
	numRe   = regexp.MustCompile(`^(0[xX][0-9a-fA-F_]+|0[bB][01_]+|0[oO][0-7_]+|[0-9][0-9_]*(\.[0-9_]*)?([eE][-+]?[0-9]+)?|\.[0-9][0-9_]*([eE][-+]?[0-9]+)?)`)
	identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*`)
	ops     = []string{"**", "//", "<<", ">>", "+", "-", "*", "/", "%", "&", "|", "^", "~", "(", ")", ","}
)

func tokenize(s string) ([]tok, error) {
	var out []tok
	for i := 0; i < len(s); {
		c := s[i]
		if c == ' ' || c == '\t' || c == '\r' {
			i++
			continue
		}
		rest := s[i:]
		if m := numRe.FindString(rest); m != "" {
			if len(m) < len(rest) && identRe.MatchString(rest[len(m):]) {
				return nil, fmt.Errorf("bad number near %q", truncateStr(rest, 12))
			}
			out = append(out, tok{tNum, m})
			i += len(m)
			continue
		}
		if m := identRe.FindString(rest); m != "" {
			out = append(out, tok{tIdent, m})
			i += len(m)
			continue
		}
		matched := false
		for _, op := range ops {
			if strings.HasPrefix(rest, op) {
				out = append(out, tok{tOp, op})
				i += len(op)
				matched = true
				break
			}
		}
		if !matched {
			return nil, fmt.Errorf("unexpected character %q", c)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("empty expression")
	}
	return out, nil
}

func truncateStr(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// binaryPrec is the precedence of each binary operator; higher binds tighter.
var binaryPrec = map[string]int{
	"|": 1, "^": 2, "&": 3,
	"<<": 4, ">>": 4,
	"+": 5, "-": 5,
	"*": 6, "/": 6, "//": 6, "%": 6,
}

const unaryPrec, powPrec = 7, 8

type calcParser struct {
	toks []tok
	pos  int
	vars map[string]*big.Rat
}

func (p *calcParser) peek() (tok, bool) {
	if p.pos < len(p.toks) {
		return p.toks[p.pos], true
	}
	return tok{}, false
}

func (p *calcParser) expect(op string) error {
	t, ok := p.peek()
	if !ok || t.kind != tOp || t.text != op {
		if !ok {
			return fmt.Errorf("expected %q at the end", op)
		}
		return fmt.Errorf("expected %q, found %q", op, t.text)
	}
	p.pos++
	return nil
}

// binary parses operators of precedence >= min (precedence climbing).
func (p *calcParser) binary(min int) (*big.Rat, error) {
	lhs, err := p.unary()
	if err != nil {
		return nil, err
	}
	for {
		t, ok := p.peek()
		if !ok || t.kind != tOp {
			return lhs, nil
		}
		prec, isBin := binaryPrec[t.text]
		if !isBin || prec < min {
			return lhs, nil
		}
		p.pos++
		rhs, err := p.binary(prec + 1)
		if err != nil {
			return nil, err
		}
		if lhs, err = applyBinary(t.text, lhs, rhs); err != nil {
			return nil, err
		}
	}
}

func (p *calcParser) unary() (*big.Rat, error) {
	t, ok := p.peek()
	if ok && t.kind == tOp && (t.text == "-" || t.text == "+" || t.text == "~") {
		p.pos++
		v, err := p.unary()
		if err != nil {
			return nil, err
		}
		switch t.text {
		case "-":
			return new(big.Rat).Neg(v), nil
		case "~":
			i, err := asInt(v, "~")
			if err != nil {
				return nil, err
			}
			return new(big.Rat).SetInt(new(big.Int).Not(i)), nil
		}
		return v, nil
	}
	return p.power()
}

// power parses atom [** unary], right-associative, binding tighter than a
// unary operator on its left (-2**2 is -4) but not on its right (2**-1).
func (p *calcParser) power() (*big.Rat, error) {
	base, err := p.atom()
	if err != nil {
		return nil, err
	}
	if t, ok := p.peek(); ok && t.kind == tOp && t.text == "**" {
		p.pos++
		exp, err := p.unary()
		if err != nil {
			return nil, err
		}
		return powRat([]*big.Rat{base, exp})
	}
	return base, nil
}

func (p *calcParser) atom() (*big.Rat, error) {
	t, ok := p.peek()
	if !ok {
		return nil, errors.New("expression ends too soon")
	}
	p.pos++
	switch t.kind {
	case tNum:
		return parseNum(t.text)
	case tIdent:
		if n, ok := p.peek(); ok && n.kind == tOp && n.text == "(" {
			p.pos++
			return p.call(t.text)
		}
		if v, ok := p.vars[t.text]; ok {
			return v, nil
		}
		return nil, fmt.Errorf("unknown name %q (assign it first: %s = ...)", t.text, t.text)
	case tOp:
		if t.text == "(" {
			v, err := p.binary(0)
			if err != nil {
				return nil, err
			}
			return v, p.expect(")")
		}
	}
	return nil, fmt.Errorf("unexpected %q", t.text)
}

func (p *calcParser) call(name string) (*big.Rat, error) {
	f, ok := calcFuncs[name]
	if !ok {
		return nil, fmt.Errorf("unknown function %s (available: %s)", name, CalcHelp())
	}
	var args []*big.Rat
	if t, ok := p.peek(); !(ok && t.kind == tOp && t.text == ")") {
		for {
			v, err := p.binary(0)
			if err != nil {
				return nil, err
			}
			args = append(args, v)
			if t, ok := p.peek(); ok && t.kind == tOp && t.text == "," {
				p.pos++
				continue
			}
			break
		}
	}
	if err := p.expect(")"); err != nil {
		return nil, err
	}
	if f.args >= 0 && len(args) != f.args {
		return nil, fmt.Errorf("%s takes %d argument(s)", name, f.args)
	}
	if f.args < 0 && len(args) == 0 {
		return nil, fmt.Errorf("%s needs at least one argument", name)
	}
	return f.fn(args)
}

type calcFunc struct {
	args int
	doc  string
	fn   func(a []*big.Rat) (*big.Rat, error)
}

var calcFuncs map[string]calcFunc

func init() {
	calcFuncs = map[string]calcFunc{
		"align":      {2, "align(x, n): round x up to a multiple of n", func(a []*big.Rat) (*big.Rat, error) { return intOp2(a, alignUp) }},
		"align_down": {2, "align_down(x, n): round x down to a multiple of n", func(a []*big.Rat) (*big.Rat, error) { return intOp2(a, alignDown) }},
		"floordiv":   {2, "floordiv(a, b): a // b, rounded toward minus infinity", func(a []*big.Rat) (*big.Rat, error) { return intOp2(a, floorDiv) }},
		"pow":        {2, "pow(a, b): a ** b (b an integer)", powRat},
		"min":        {-1, "min(a, b, ...)", func(a []*big.Rat) (*big.Rat, error) { return pick(a, -1) }},
		"max":        {-1, "max(a, b, ...)", func(a []*big.Rat) (*big.Rat, error) { return pick(a, 1) }},
		"abs":        {1, "abs(x)", func(a []*big.Rat) (*big.Rat, error) { return new(big.Rat).Abs(a[0]), nil }},
		"bits":       {3, "bits(x, hi, lo): bits hi..lo of x, inclusive", bitsOf},
		"sext":       {2, "sext(x, n): sign-extend the low n bits of x", sext},
		"s8":         {1, "s8(x): low 8 bits as signed", func(a []*big.Rat) (*big.Rat, error) { return sext([]*big.Rat{a[0], big.NewRat(8, 1)}) }},
		"s16":        {1, "s16(x): low 16 bits as signed", func(a []*big.Rat) (*big.Rat, error) { return sext([]*big.Rat{a[0], big.NewRat(16, 1)}) }},
		"s32":        {1, "s32(x): low 32 bits as signed", func(a []*big.Rat) (*big.Rat, error) { return sext([]*big.Rat{a[0], big.NewRat(32, 1)}) }},
		"u8":         {1, "u8(x): x mod 2**8", func(a []*big.Rat) (*big.Rat, error) { return maskBits(a[0], 8) }},
		"u16":        {1, "u16(x): x mod 2**16", func(a []*big.Rat) (*big.Rat, error) { return maskBits(a[0], 16) }},
		"u32":        {1, "u32(x): x mod 2**32", func(a []*big.Rat) (*big.Rat, error) { return maskBits(a[0], 32) }},
		"bswap16":    {1, "bswap16(x): swap the byte order of a 16-bit value", func(a []*big.Rat) (*big.Rat, error) { return bswap(a[0], 2) }},
		"bswap32":    {1, "bswap32(x): swap the byte order of a 32-bit value", func(a []*big.Rat) (*big.Rat, error) { return bswap(a[0], 4) }},
		"and_not": {2, "and_not(a, b): a & ~b", func(a []*big.Rat) (*big.Rat, error) {
			return intOp2(a, func(x, y *big.Int) (*big.Int, error) { return new(big.Int).AndNot(x, y), nil })
		}},
		"round": {1, "round(x): nearest integer (halves away from zero)", roundRat},
		"trunc": {1, "trunc(x): integer part", func(a []*big.Rat) (*big.Rat, error) {
			return new(big.Rat).SetInt(new(big.Int).Quo(a[0].Num(), a[0].Denom())), nil
		}},
	}
}

// CalcHelp describes the syntax and functions, for the tool description.
func CalcHelp() string {
	names := []string{"align", "align_down", "floordiv", "pow", "bits", "sext", "s8", "s16", "s32", "u8", "u16", "u32", "bswap16", "bswap32", "and_not", "min", "max", "abs", "round", "trunc"}
	var b strings.Builder
	for _, n := range names {
		b.WriteString(calcFuncs[n].doc + "; ")
	}
	return strings.TrimSuffix(b.String(), "; ")
}

func parseNum(text string) (*big.Rat, error) {
	t := strings.ReplaceAll(text, "_", "")
	if i, ok := new(big.Int).SetString(t, 0); ok {
		return new(big.Rat).SetInt(i), nil
	}
	if strings.HasPrefix(t, "0") && len(t) > 1 && !strings.ContainsAny(t, ".eE") {
		// Python rejects 017; read it as decimal rather than octal.
		if i, ok := new(big.Int).SetString(t, 10); ok {
			return new(big.Rat).SetInt(i), nil
		}
	}
	if r, ok := new(big.Rat).SetString(t); ok {
		return r, nil
	}
	return nil, fmt.Errorf("bad number %s", text)
}

func applyBinary(op string, a, b *big.Rat) (*big.Rat, error) {
	switch op {
	case "+":
		return new(big.Rat).Add(a, b), nil
	case "-":
		return new(big.Rat).Sub(a, b), nil
	case "*":
		return new(big.Rat).Mul(a, b), nil
	case "/":
		if b.Sign() == 0 {
			return nil, errors.New("division by zero")
		}
		return new(big.Rat).Quo(a, b), nil
	case "//":
		return intOp2([]*big.Rat{a, b}, floorDiv)
	}
	x, err := asInt(a, op)
	if err != nil {
		return nil, err
	}
	y, err := asInt(b, op)
	if err != nil {
		return nil, err
	}
	var r *big.Int
	switch op {
	case "%":
		if y.Sign() == 0 {
			return nil, errors.New("modulo by zero")
		}
		q, _ := floorDiv(x, y)
		r = new(big.Int).Sub(x, q.Mul(q, y)) // Python: the sign of the divisor
	case "&":
		r = new(big.Int).And(x, y)
	case "|":
		r = new(big.Int).Or(x, y)
	case "^":
		r = new(big.Int).Xor(x, y)
	case "<<", ">>":
		if y.Sign() < 0 || y.BitLen() > 16 {
			return nil, errors.New("shift count must be 0..65535")
		}
		if op == "<<" {
			r = new(big.Int).Lsh(x, uint(y.Int64()))
		} else {
			r = new(big.Int).Rsh(x, uint(y.Int64()))
		}
	default:
		return nil, fmt.Errorf("unsupported operator %s", op)
	}
	return new(big.Rat).SetInt(r), nil
}

func asInt(v *big.Rat, what string) (*big.Int, error) {
	if !v.IsInt() {
		return nil, fmt.Errorf("%s needs integers, got %s", what, v.FloatString(6))
	}
	return new(big.Int).Set(v.Num()), nil
}

func intOp2(a []*big.Rat, f func(x, y *big.Int) (*big.Int, error)) (*big.Rat, error) {
	x, err := asInt(a[0], "this function")
	if err != nil {
		return nil, err
	}
	y, err := asInt(a[1], "this function")
	if err != nil {
		return nil, err
	}
	r, err := f(x, y)
	if err != nil {
		return nil, err
	}
	return new(big.Rat).SetInt(r), nil
}

func floorDiv(x, y *big.Int) (*big.Int, error) {
	if y.Sign() == 0 {
		return nil, errors.New("division by zero")
	}
	q, m := new(big.Int).DivMod(x, y, new(big.Int)) // Euclidean: m >= 0
	if m.Sign() != 0 && y.Sign() < 0 {
		q.Sub(q, big.NewInt(1)) // Euclidean rounds toward +inf for y < 0
	}
	return q, nil
}

func alignDown(x, n *big.Int) (*big.Int, error) {
	if n.Sign() <= 0 {
		return nil, errors.New("alignment must be positive")
	}
	q, _ := floorDiv(x, n)
	return q.Mul(q, n), nil
}

func alignUp(x, n *big.Int) (*big.Int, error) {
	if n.Sign() <= 0 {
		return nil, errors.New("alignment must be positive")
	}
	d, _ := alignDown(x, n)
	if d.Cmp(x) != 0 {
		d.Add(d, n)
	}
	return d, nil
}

func powRat(a []*big.Rat) (*big.Rat, error) {
	e, err := asInt(a[1], "pow's exponent")
	if err != nil {
		return nil, err
	}
	if e.BitLen() > 12 {
		return nil, errors.New("pow's exponent must be within -4095..4095")
	}
	neg := e.Sign() < 0
	e.Abs(e)
	num := new(big.Int).Exp(a[0].Num(), e, nil)
	den := new(big.Int).Exp(a[0].Denom(), e, nil)
	if neg {
		if num.Sign() == 0 {
			return nil, errors.New("zero to a negative power")
		}
		num, den = den, num
	}
	return new(big.Rat).SetFrac(num, den), nil
}

func pick(a []*big.Rat, sign int) (*big.Rat, error) {
	best := a[0]
	for _, v := range a[1:] {
		if v.Cmp(best) == sign {
			best = v
		}
	}
	return best, nil
}

func bitsOf(a []*big.Rat) (*big.Rat, error) {
	x, err := asInt(a[0], "bits")
	if err != nil {
		return nil, err
	}
	hi, err := asInt(a[1], "bits")
	if err != nil {
		return nil, err
	}
	lo, err := asInt(a[2], "bits")
	if err != nil {
		return nil, err
	}
	if lo.Sign() < 0 || hi.Cmp(lo) < 0 || hi.BitLen() > 16 {
		return nil, errors.New("bits(x, hi, lo) needs 0 <= lo <= hi")
	}
	width := uint(hi.Int64() - lo.Int64() + 1)
	r := new(big.Int).Rsh(x, uint(lo.Int64()))
	return new(big.Rat).SetInt(r.And(r, new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), width), big.NewInt(1)))), nil
}

func maskBits(v *big.Rat, n uint) (*big.Rat, error) {
	x, err := asInt(v, "masking")
	if err != nil {
		return nil, err
	}
	m := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), n), big.NewInt(1))
	return new(big.Rat).SetInt(new(big.Int).And(x, m)), nil
}

func sext(a []*big.Rat) (*big.Rat, error) {
	n, err := asInt(a[1], "sext")
	if err != nil {
		return nil, err
	}
	if n.Sign() <= 0 || n.BitLen() > 16 {
		return nil, errors.New("sext width must be 1..65535")
	}
	w := uint(n.Int64())
	m, err := maskBits(a[0], w)
	if err != nil {
		return nil, err
	}
	x := m.Num()
	if x.Bit(int(w-1)) == 1 {
		x = new(big.Int).Sub(x, new(big.Int).Lsh(big.NewInt(1), w))
	}
	return new(big.Rat).SetInt(x), nil
}

func bswap(v *big.Rat, nbytes int) (*big.Rat, error) {
	m, err := maskBits(v, uint(8*nbytes))
	if err != nil {
		return nil, err
	}
	b := m.Num().FillBytes(make([]byte, nbytes))
	for i, j := 0, len(b)-1; i < j; i, j = i+1, j-1 {
		b[i], b[j] = b[j], b[i]
	}
	return new(big.Rat).SetInt(new(big.Int).SetBytes(b)), nil
}

func roundRat(a []*big.Rat) (*big.Rat, error) {
	v := a[0]
	half := big.NewRat(1, 2)
	t := new(big.Rat).Abs(v)
	t.Add(t, half)
	i := new(big.Int).Quo(t.Num(), t.Denom())
	if v.Sign() < 0 {
		i.Neg(i)
	}
	return new(big.Rat).SetInt(i), nil
}

// formatRat shows an integer in hex and decimal (and as unsigned 32-bit
// hex when negative), and a fraction as a decimal and an exact ratio.
func formatRat(v *big.Rat) string {
	if v.IsInt() {
		i := v.Num()
		if i.Sign() < 0 {
			s := fmt.Sprintf("-0x%X (%s)", new(big.Int).Neg(i), i)
			if i.BitLen() <= 32 {
				u := new(big.Int).Add(i, new(big.Int).Lsh(big.NewInt(1), 32))
				s += fmt.Sprintf(" [u32: 0x%X]", u)
			}
			return s
		}
		return fmt.Sprintf("0x%X (%s)", i, i)
	}
	return fmt.Sprintf("%s (exactly %s)", strings.TrimRight(v.FloatString(12), "0"), v.RatString())
}
