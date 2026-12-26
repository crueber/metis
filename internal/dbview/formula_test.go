package dbview

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

func testFormulaCtx() FormulaContext {
	fixedNow := time.Date(2026, 6, 15, 14, 30, 45, 0, time.UTC)
	props := map[string]FormulaValue{
		"Price":    NumberValue(25.5),
		"Qty":      NumberValue(4),
		"D":        NumberValue(0),
		"NonZero":  NumberValue(5),
		"Name":     StringValue("  Metis Notes  "),
		"EmptyStr": StringValue(""),
		"Done":     BoolValue(true),
		"Due":      DateValue(time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC)),
		"DueStr":   StringValue("2026-06-25"),
	}
	return FormulaContext{
		Now: fixedNow,
		ResolveProp: func(name string) (FormulaValue, error) {
			if v, ok := props[name]; ok {
				return v, nil
			}
			return EmptyValue(), nil
		},
	}
}

func TestFormulaLiteralsAndOperators(t *testing.T) {
	ctx := testFormulaCtx()

	cases := []struct {
		expr string
		want FormulaValue
	}{
		{"42", NumberValue(42)},
		{"3.14", NumberValue(3.14)},
		{".5", NumberValue(0.5)},
		{"1e3", NumberValue(1000)},
		{`"hello\nworld\t\"quoted\"\\"`, StringValue("hello\nworld\t\"quoted\"\\")},
		{`'single\'s'`, StringValue("single's")},
		{"true", BoolValue(true)},
		{"false", BoolValue(false)},
		{"null", EmptyValue()},
		{"empty", EmptyValue()},

		// Arithmetic & precedence
		{"1 + 2 * 3", NumberValue(7)},
		{"(1 + 2) * 3", NumberValue(9)},
		{"10 - 3 - 2", NumberValue(5)},
		{"20 / 4 / 2", NumberValue(2.5)},
		{"10 % 3", NumberValue(1)},
		{"-5 + +8", NumberValue(3)},
		{"--5", NumberValue(5)},

		// String concatenation with +
		{`"hello" + " " + "world"`, StringValue("hello world")},
		{`"count: " + 42`, StringValue("count: 42")},
		{`42 + "px"`, StringValue("42px")},

		// Comparisons & equality
		{"3 == 3", BoolValue(true)},
		{"3 != 4", BoolValue(true)},
		{"null == empty", BoolValue(true)},
		{"0 == empty", BoolValue(false)},
		{`"a" < "b"`, BoolValue(true)},
		{`2 <= 2 && 3 > 2 && 4 >= 4`, BoolValue(true)},
		{`prop("Missing") < 10`, BoolValue(false)},

		// Logical operators & short-circuiting
		{"true || (1 / 0 == 0)", BoolValue(true)},
		{"false && (1 / 0 == 0)", BoolValue(false)},
		{"false or true", BoolValue(true)},
		{"true and false", BoolValue(false)},
		{"!false", BoolValue(true)},
		{"not (1 == 2)", BoolValue(true)},
	}

	for _, tc := range cases {
		got, err := EvalFormula(tc.expr, ctx)
		if err != nil {
			t.Fatalf("EvalFormula(%q) unexpected error: %v", tc.expr, err)
		}
		if !valuesEqual(got, tc.want) {
			t.Fatalf("EvalFormula(%q) = %#v, want %#v", tc.expr, got, tc.want)
		}
	}
}

func TestFormulaPropRefsAndShortCircuitIf(t *testing.T) {
	expr := `if(prop("D") != 0, 100 / prop("D"), prop("Price") * prop("Qty") + prop("D"))`
	ast, err := ParseFormula(expr)
	if err != nil {
		t.Fatalf("ParseFormula failed: %v", err)
	}
	wantRefs := []string{"D", "Price", "Qty"}
	if len(ast.PropRefs) != len(wantRefs) {
		t.Fatalf("PropRefs = %v, want %v", ast.PropRefs, wantRefs)
	}
	for i := range wantRefs {
		if ast.PropRefs[i] != wantRefs[i] {
			t.Fatalf("PropRefs[%d] = %q, want %q", i, ast.PropRefs[i], wantRefs[i])
		}
	}

	// D == 0: must short-circuit and avoid 100 / 0!
	got, err := ast.Eval(testFormulaCtx())
	if err != nil {
		t.Fatalf("Eval with D=0 failed: %v", err)
	}
	if got.Kind != KindNumber || got.Num != 102 {
		t.Fatalf("Eval with D=0 = %#v, want 102", got)
	}

	// D == 4: takes true branch 100 / 4 = 25.
	ctx := FormulaContext{
		ResolveProp: func(name string) (FormulaValue, error) {
			if name == "D" {
				return NumberValue(4), nil
			}
			return EmptyValue(), nil
		},
	}
	got, err = ast.Eval(ctx)
	if err != nil {
		t.Fatalf("Eval with D=4 failed: %v", err)
	}
	if got.Kind != KindNumber || got.Num != 25 {
		t.Fatalf("Eval with D=4 = %#v, want 25", got)
	}

	// Nil ResolveProp returns KindEmpty cleanly.
	got, err = EvalFormula(`prop("Anything")`, FormulaContext{})
	if err != nil {
		t.Fatalf("Eval with nil ResolveProp failed: %v", err)
	}
	if got.Kind != KindEmpty {
		t.Fatalf("expected KindEmpty, got %#v", got)
	}

	// Error from ResolveProp propagates.
	boom := errors.New("db error")
	_, err = EvalFormula(`prop("X")`, FormulaContext{
		ResolveProp: func(string) (FormulaValue, error) { return EmptyValue(), boom },
	})
	if !errors.Is(err, boom) {
		t.Fatalf("expected boom error, got %v", err)
	}
}

func TestFormulaFunctionsMathStringDate(t *testing.T) {
	ctx := testFormulaCtx()

	cases := []struct {
		expr string
		want FormulaValue
	}{
		// empty & coalesce
		{`empty(null)`, BoolValue(true)},
		{`empty("")`, BoolValue(true)},
		{`empty(0)`, BoolValue(false)},
		{`empty(false)`, BoolValue(false)},
		{`coalesce(null, prop("EmptyStr"), prop("NonZero"), 1 / 0)`, NumberValue(5)},
		{`coalesce(null, "")`, EmptyValue()},

		// numeric
		{`abs(-42.5)`, NumberValue(42.5)},
		{`round(3.14159, 2)`, NumberValue(3.14)},
		{`round(3.6)`, NumberValue(4)},
		{`round(1234, -2)`, NumberValue(1200)},
		{`floor(3.9)`, NumberValue(3)},
		{`ceil(3.1)`, NumberValue(4)},
		{`min(10, 3, 7, -2)`, NumberValue(-2)},
		{`max(10, 3, 7, -2)`, NumberValue(10)},
		{`pow(2, 10)`, NumberValue(1024)},
		{`sqrt(81)`, NumberValue(9)},
		{`toNumber("42.5")`, NumberValue(42.5)},
		{`toNumber(true)`, NumberValue(1)},
		{`toNumber(false)`, NumberValue(0)},
		{`toNumber(null)`, NumberValue(0)},

		// string (case-insensitive function names too)
		{`CONCAT("a", 1, true, null)`, StringValue("a1true")},
		{`LENGTH("héllo")`, NumberValue(5)},
		{`lower("MeTiS")`, StringValue("metis")},
		{`upper("MeTiS")`, StringValue("METIS")},
		{`trim(prop("Name"))`, StringValue("Metis Notes")},
		{`contains("hello world", "world")`, BoolValue(true)},
		{`replace("foo bar foo", "foo", "baz")`, StringValue("baz bar baz")},
		{`slice("héllo", 1, 4)`, StringValue("éll")},
		{`slice("abcdef", -3)`, StringValue("def")},
		{`slice("abc", 5, 10)`, StringValue("")},
		{`format(123.45)`, StringValue("123.45")},

		// date
		{`formatDate(now(), "YYYY-MM-DD HH:mm")`, StringValue("2026-06-15 14:30")},
		{`formatDate(today())`, StringValue("2026-06-15")},
		{`formatDate(prop("Due"), "MMM D, YYYY")`, StringValue("Jun 20, 2026")},
		{`year(prop("Due"))`, NumberValue(2026)},
		{`month(prop("Due"))`, NumberValue(6)},
		{`day(prop("Due"))`, NumberValue(20)},
		{`dateBetween(prop("Due"), today(), "days")`, NumberValue(5)},
		{`dateBetween(prop("DueStr"), today(), "days")`, NumberValue(10)},
		{`dateBetween(dateAdd(today(), 14, "days"), today(), "weeks")`, NumberValue(2)},
		{`dateBetween(dateAdd(today(), 3, "months"), today(), "months")`, NumberValue(3)},
		{`dateBetween(dateAdd(today(), 2, "years"), today(), "years")`, NumberValue(2)},
		{`dateBetween(dateAdd(today(), 36, "hours"), today(), "hours")`, NumberValue(36)},
		{`dateBetween(dateAdd(today(), 90, "minutes"), today(), "minutes")`, NumberValue(90)},
	}

	for _, tc := range cases {
		got, err := EvalFormula(tc.expr, ctx)
		if err != nil {
			t.Fatalf("EvalFormula(%q) unexpected error: %v", tc.expr, err)
		}
		if !valuesEqual(got, tc.want) {
			t.Fatalf("EvalFormula(%q) = %#v, want %#v", tc.expr, got, tc.want)
		}
	}
}

func TestFormulaValueMethodsAndFormat(t *testing.T) {
	if s := NumberValue(42).Format("plain", ""); s != "42" {
		t.Fatalf("plain format = %q", s)
	}
	if s := NumberValue(12.5).Format("currency", "USD"); s != "$12.50" {
		t.Fatalf("currency USD = %q", s)
	}
	if s := NumberValue(-12.5).Format("currency", "EUR"); s != "-€12.50" {
		t.Fatalf("currency EUR neg = %q", s)
	}
	if s := NumberValue(0.29).Format("percent", ""); s != "29%" {
		t.Fatalf("percent = %q", s)
	}
	if s := NumberValue(0.5).Format("bar", ""); s != "█████░░░░░ 50%" {
		t.Fatalf("bar 0.5 = %q", s)
	}
	if s := NumberValue(80).Format("bar", ""); s != "████████░░ 80%" {
		t.Fatalf("bar 80 = %q", s)
	}
	d := DateValue(time.Date(2026, 12, 22, 15, 4, 5, 0, time.UTC))
	if s := d.Format("currency", "USD"); s != "2026-12-22" {
		t.Fatalf("date format = %q", s)
	}
	if !NumberValue(1).IsTruthy() || NumberValue(0).IsTruthy() || NumberValue(math.NaN()).IsTruthy() {
		t.Fatalf("unexpected number truthiness")
	}
	if !StringValue("x").IsTruthy() || StringValue("").IsTruthy() {
		t.Fatalf("unexpected string truthiness")
	}
	if !d.IsTruthy() || EmptyValue().IsTruthy() {
		t.Fatalf("unexpected date/empty truthiness")
	}
}

func TestFormulaStringCap(t *testing.T) {
	big := strings.Repeat("a", 2000)
	ctx := FormulaContext{
		ResolveProp: func(name string) (FormulaValue, error) {
			if name == "Big" {
				return StringValue(big), nil
			}
			return EmptyValue(), nil
		},
	}
	got, err := EvalFormula(`format(concat(prop("Big"), prop("Big"), prop("Big")))`, ctx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Kind != KindString || len(got.Str) != MaxFormulaStrLen {
		t.Fatalf("expected capped string len %d, got kind=%v len=%d", MaxFormulaStrLen, got.Kind, len(got.Str))
	}
}

func TestFormulaErrorsAndBounds(t *testing.T) {
	ctx := testFormulaCtx()

	errExprs := []struct {
		name string
		expr string
	}{
		{"empty", "   "},
		{"invalid_utf8", string([]byte{0xff, 0xfe})},
		{"too_long", strings.Repeat("1+", MaxFormulaLen/2) + "1"},
		{"too_deep_parens", strings.Repeat("(", MaxFormulaDepth+1) + "1" + strings.Repeat(")", MaxFormulaDepth+1)},
		{"too_deep_calls", strings.Repeat("abs(", MaxFormulaDepth+1) + "1" + strings.Repeat(")", MaxFormulaDepth+1)},
		{"too_many_nodes", strings.Repeat("1+", MaxFormulaNodes/2+1) + "1"},
		{"unterminated_string", `"hello`},
		{"invalid_escape", `"hello\q"`},
		{"unterminated_paren", `(1 + 2`},
		{"trailing_token", `1 2`},
		{"unknown_ident", `foo`},
		{"unknown_func", `eval("1")`},
		{"wrong_arity", `if(true, 1)`},
		{"div_zero", `10 / 0`},
		{"mod_zero", `10 % 0`},
		{"sqrt_neg", `sqrt(-1)`},
		{"pow_inf", `pow(1e308, 2)`},
		{"bad_tonumber", `toNumber("abc")`},
		{"type_mismatch_add", `1 - "a"`},
		{"type_mismatch_cmp", `1 < "a"`},
		{"invalid_date_unit", `dateBetween(today(), today(), "centuries")`},
	}

	for _, tc := range errExprs {
		_, err := EvalFormula(tc.expr, ctx)
		if err == nil {
			t.Errorf("%s: expected error for %q, got nil", tc.name, tc.expr)
		}
	}
}

func TestRenameFormulaPropertyRefs(t *testing.T) {
	cases := []struct {
		name    string
		expr    string
		oldName string
		newName string
		want    string
		changed bool
	}{
		{
			name:    "basic_double_quote",
			expr:    `prop("Cost") * prop("Qty")`,
			oldName: "Cost",
			newName: "Unit Cost",
			want:    `prop("Unit Cost") * prop("Qty")`,
			changed: true,
		},
		{
			name:    "single_quote_and_case_insensitive",
			expr:    `PROP('cost') + 10`,
			oldName: "Cost",
			newName: "Base Cost",
			want:    `PROP('Base Cost') + 10`,
			changed: true,
		},
		{
			name:    "preserves_non_prop_strings_and_substrings",
			expr:    `concat("prop(\"Cost\") Cost ", prop("Cost"), prop("Costly"))`,
			oldName: "Cost",
			newName: "Price",
			want:    `concat("prop(\"Cost\") Cost ", prop("Price"), prop("Costly"))`,
			changed: true,
		},
		{
			name:    "escapes_quotes_in_new_name",
			expr:    `prop("Cost") * 2`,
			oldName: "Cost",
			newName: `Unit "Cost"`,
			want:    `prop("Unit \"Cost\"") * 2`,
			changed: true,
		},
		{
			name:    "no_match",
			expr:    `prop("Price") * 2`,
			oldName: "Cost",
			newName: "Unit Cost",
			want:    `prop("Price") * 2`,
			changed: false,
		},
		{
			name:    "invalid_formula_noop",
			expr:    `prop("Cost" +`,
			oldName: "Cost",
			newName: "Unit Cost",
			want:    `prop("Cost" +`,
			changed: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, changed := RenameFormulaPropertyRefs(tc.expr, tc.oldName, tc.newName)
			if changed != tc.changed || got != tc.want {
				t.Fatalf("RenameFormulaPropertyRefs(%q, %q, %q) = (%q, %v), want (%q, %v)",
					tc.expr, tc.oldName, tc.newName, got, changed, tc.want, tc.changed)
			}
		})
	}
}

func FuzzFormula(f *testing.F) {
	seeds := []string{
		`1 + 2 * 3`,
		`if(prop("D") != 0, 100 / prop("D"), 0)`,
		`concat(upper(trim(prop("Name"))), "!", format(round(prop("Price"), 1)))`,
		`dateBetween(prop("Due"), today(), "days")`,
		`formatDate(dateAdd(now(), -7, "days"), "YYYY-MM-DD HH:mm")`,
		`coalesce(null, "", prop("NonZero"))`,
		`sqrt(abs(-16)) + pow(2, 3) - floor(3.9) + ceil(1.1)`,
		`slice("hello", -3, 5)`,
		`!empty(prop("Name")) && contains(prop("Name"), "Metis")`,
		`((((1))))`,
		`"unterminated`,
		`1 / 0`,
	}
	for _, s := range seeds {
		f.Add(s)
	}

	ctx := testFormulaCtx()
	f.Fuzz(func(t *testing.T, expr string) {
		res1, err1 := EvalFormula(expr, ctx)
		res2, err2 := EvalFormula(expr, ctx)

		if (err1 == nil) != (err2 == nil) {
			t.Fatalf("non-deterministic error presence for %q: err1=%v err2=%v", expr, err1, err2)
		}
		if err1 == nil && !valuesEqual(res1, res2) {
			t.Fatalf("non-deterministic result for %q: res1=%#v res2=%#v", expr, res1, res2)
		}
	})
}
