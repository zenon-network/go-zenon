package rpc

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/codec/jsonx"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Regression and parity tests for LUP-198 (issue #61): nested descendantBlocks
// must parse in linear time and memory, with results and errors identical to
// the previous per-level json.RawMessage parser, which is kept below as
// legacyParseIncomingAccountBlockJSON and used as the oracle.

var descFixture = strings.NewReplacer(
	"{{addr}}", types.PlasmaContract.String(),
	"{{addr2}}", types.TokenContract.String(),
	"{{hash}}", types.NewHash([]byte("lup-198")).String(),
	"{{zts}}", types.ZnnTokenStandard.String(),
	"{{bigdata}}", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0xA5}, 200)),
)

// requireDescendantParity parses raw with both implementations and fails
// unless the block trees, negative-amount flags and errors are identical.
func requireDescendantParity(t testing.TB, name string, raw []byte) (*nom.AccountBlock, error) {
	t.Helper()
	wantBlk, wantNeg, wantErr := legacyParseIncomingAccountBlockJSON(raw)
	gotBlk, gotNeg, gotErr := parseIncomingAccountBlockJSON(raw)
	if !sameParseError(gotErr, wantErr) {
		t.Fatalf("%s: error mismatch\n input: %s\n   got: %#v\n  want: %#v", name, clipJSON(raw), gotErr, wantErr)
	}
	if gotNeg != wantNeg {
		t.Fatalf("%s: negative amount flag = %v, want %v\n input: %s", name, gotNeg, wantNeg, clipJSON(raw))
	}
	if !reflect.DeepEqual(gotBlk, wantBlk) {
		t.Fatalf("%s: block tree mismatch\n input: %s\n   got: %s\n  want: %s", name, clipJSON(raw), dumpBlock(gotBlk), dumpBlock(wantBlk))
	}
	return gotBlk, gotErr
}

func sameParseError(a, b error) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	ra, okA := a.(*RPCError)
	rb, okB := b.(*RPCError)
	if okA != okB {
		return false
	}
	if okA {
		return ra.Code == rb.Code && ra.Message == rb.Message
	}
	return reflect.TypeOf(a) == reflect.TypeOf(b) && a.Error() == b.Error()
}

func clipJSON(raw []byte) string {
	const limit = 600
	if len(raw) > limit {
		return fmt.Sprintf("%s… (%d bytes)", raw[:limit], len(raw))
	}
	return string(raw)
}

func dumpBlock(b *nom.AccountBlock) string {
	if b == nil {
		return "<nil>"
	}
	out, err := json.Marshal(b)
	if err != nil {
		return fmt.Sprintf("%+v", *b)
	}
	return clipJSON(out)
}

// descendantParityCases are hand-written vectors over the valid shapes and the
// malformed shapes whose error text and precedence the P7 suite pins.
var descendantParityCases = []struct {
	name    string
	raw     string
	wantErr string // exact RPCError message, or "" for success
}{
	// Valid shapes.
	{"root only", `{"version":1,"address":"{{addr}}","amount":"10","tokenStandard":"{{zts}}"}`, ""},
	{"one child", `{"version":1,"descendantBlocks":[{"version":2,"height":3,"address":"{{addr2}}"}]}`, ""},
	{"siblings and grandchildren", `{"version":1,"descendantBlocks":[{"version":2,"descendantBlocks":[{"version":3,"hash":"{{hash}}"},{"height":9}]},{"blockType":4,"descendantBlocks":[{"version":5,"data":"{{bigdata}}"}]}]}`, ""},
	{"whitespace everywhere", " {\n\t\"version\" : 1 ,\r\n \"descendantBlocks\" :\t[ { \"version\" : 2 , \"descendantBlocks\" : [ { \"height\" : 1 } ] } , { \"height\" : 4 } ] } \n", ""},
	{"empty descendant array", `{"version":1,"descendantBlocks":[]}`, ""},
	{"empty descendant array with space", `{"version":1,"descendantBlocks":[ ]}`, ""},
	{"null descendants", `{"version":1,"descendantBlocks":null}`, ""},
	{"large data at every level", `{"version":1,"data":"{{bigdata}}","descendantBlocks":[{"version":2,"data":"{{bigdata}}","descendantBlocks":[{"version":3,"data":"{{bigdata}}"}]}]}`, ""},
	{"negative amount at root", `{"version":1,"amount":"-5","descendantBlocks":[{"version":2}]}`, ""},
	{"negative amount in child is ignored", `{"version":1,"descendantBlocks":[{"version":2,"amount":"-5"}]}`, ""},
	{"non-hex nonce tolerated", `{"version":1,"nonce":"zz","descendantBlocks":[{"version":2,"nonce":"0102030405060708"}]}`, ""},
	{"totalPlasma fallback", `{"version":1,"totalPlasma":7,"descendantBlocks":[{"version":2,"usedPlasma":3,"totalPlasma":9}]}`, ""},
	{"momentumAcknowledged", `{"version":1,"momentumAcknowledged":{"hash":"{{hash}}","height":5},"descendantBlocks":[{"version":2,"momentumAcknowledged":null}]}`, ""},

	// Field-name matching follows encoding/json: exact, then case-folded, after unescaping.
	{"key upper camel", `{"version":1,"DescendantBlocks":[{"version":2}]}`, ""},
	{"key all caps", `{"version":1,"DESCENDANTBLOCKS":[{"version":2}]}`, ""},
	{"key lower", `{"version":1,"descendantblocks":[{"version":2}]}`, ""},
	// Backquoted fixtures below hold literal JSON \uXXXX escapes; the "raw"
	// ones are Go-quoted, so their non-ASCII rune reaches the parser as UTF-8.
	{"key escaped letter", `{"version":1,"descendant\u0042locks":[{"version":2}]}`, ""},
	{"key escaped first letter", `{"version":1,"\u0064escendantBlocks":[{"version":2}]}`, ""},
	{"key fully escaped", `{"version":1,"\u0064\u0065\u0073\u0063\u0065\u006e\u0064\u0061\u006E\u0074\u0042\u006c\u006F\u0063\u006B\u0073":[{"version":2}]}`, ""},
	{"key kelvin sign raw", "{\"version\":1,\"descendantBloc\u212as\":[{\"version\":2}]}", ""},
	{"key kelvin sign escaped", `{"version":1,"descendantBloc\u212As":[{"version":2}]}`, ""},
	{"key long s raw", "{\"version\":1,\"de\u017fcendantBlocks\":[{\"version\":2}]}", ""},
	{"key long s escaped", `{"version":1,"de\u017Fcendantblocks":[{"version":2}]}`, ""},
	{"key escaped duplicate wins", `{"version":1,"descendantBlocks":[{"version":2}],"descendant\u0042locks":[{"version":3}]}`, ""},
	{"key with underscore is unknown", `{"version":1,"descendant_blocks":[null,{}]}`, ""},
	{"key with dash is unknown", `{"version":1,"descendant-blocks":[1]}`, ""},
	{"key prefix is unknown", `{"version":1,"descendantBlock":[1]}`, ""},
	{"key with trailing space is unknown", `{"version":1,"descendantBlocks ":[1]}`, ""},
	{"key with escaped quote is unknown", `{"version":1,"descendantBlocks\"":[1]}`, ""},
	{"key with invalid utf8 is unknown", "{\"version\":1,\"descendantBlock\xff\":[1]}", ""},

	// Duplicate keys: the last value wins, exactly as encoding/json decides
	// for []json.RawMessage, and the winning array is parsed whole. This pins
	// v1's own behaviour (see selectedDescendants); upstream go-zenon merges a
	// later array's elements into the earlier ones field by field instead.
	{"duplicate array then array", `{"version":1,"descendantBlocks":[{"version":2}],"descendantBlocks":[{"version":3},{"version":4}]}`, ""},
	{"duplicate array then null", `{"version":1,"descendantBlocks":[null],"descendantBlocks":null}`, ""},
	{"duplicate null then array", `{"version":1,"descendantBlocks":null,"descendantBlocks":[{"version":3}]}`, ""},
	{"duplicate array then empty", `{"version":1,"descendantBlocks":[{}],"descendantBlocks":[]}`, ""},
	{"duplicate mixed case", `{"version":1,"descendantBlocks":[{"version":2}],"DescendantBlocks":[{"version":3}]}`, ""},
	{"losing array is never parsed", `{"version":1,"descendantBlocks":[1,null,{}],"DESCENDANTBLOCKS":[{"version":3}]}`, ""},

	// descendantBlocks keys that do not belong to a block are not descendants.
	{"descendants under momentumAcknowledged", `{"version":1,"momentumAcknowledged":{"height":1,"descendantBlocks":[null]}}`, ""},
	{"descendants under unknown key", `{"version":1,"x":{"descendantBlocks":[{"descendantBlocks":[1]}]},"y":[{"descendantBlocks":[null]}]}`, ""},
	{"brackets and quotes inside strings", `{"version":1,"nonce":"\"]}[{\\","x\\\"y":["]",{"a":"}"}],"descendantBlocks":[{"version":2,"nonce":"[\"\\\\\"]"}]}`, ""},

	// Malformed descendants (P7 vectors and their neighbours).
	{"null element", `{"version":1,"descendantBlocks":[null]}`, "invalid argument 0: descendant block must not be null"},
	{"empty object element", `{"version":1,"descendantBlocks":[{}]}`, "invalid argument 0: descendant block must not be empty"},
	{"zero-valued element", `{"version":0,"descendantBlocks":[{"version":0,"height":0,"blockType":0}]}`, "invalid argument 0: descendant block must not be empty"},
	{"number element", `{"version":1,"descendantBlocks":[1]}`, ""},
	{"string element", `{"version":1,"descendantBlocks":["x"]}`, ""},
	{"bool element", `{"version":1,"descendantBlocks":[true]}`, ""},
	{"array element", `{"version":1,"descendantBlocks":[[{"version":1}]]}`, ""},
	{"descendants object", `{"version":1,"descendantBlocks":{}}`, ""},
	{"descendants string", `{"version":1,"descendantBlocks":"x"}`, ""},
	{"descendants number", `{"version":1,"descendantBlocks":1}`, ""},
	{"descendants bool", `{"version":1,"descendantBlocks":true}`, ""},
	{"descendants object at depth 2", `{"version":1,"descendantBlocks":[{"version":2,"descendantBlocks":{"a":1}}]}`, ""},
	{"duplicate array then object", `{"version":1,"descendantBlocks":[{"version":2}],"descendantBlocks":{}}`, ""},
	{"duplicate object then array", `{"version":1,"descendantBlocks":{},"descendantBlocks":[{"version":2}]}`, ""},
	{"type error then abort error", `{"version":"x","descendantBlocks":[{"version":2}],"amount":5}`, ""},
	{"abort error then type error", `{"amount":5,"descendantBlocks":[{"version":2}],"version":"x"}`, ""},
	{"null element after valid sibling", `{"version":1,"descendantBlocks":[{"version":2},null]}`, "invalid argument 0: descendant block must not be null"},
	{"sibling error beats grandchild error", `{"version":1,"descendantBlocks":[{"version":2,"descendantBlocks":[{"amount":5}]},{"version":3,"hash":"zz"}]}`, ""},
	{"last frame is processed first", `{"version":1,"descendantBlocks":[{"version":2,"descendantBlocks":[{"version":4,"amount":7}]},{"version":3,"descendantBlocks":[{"version":5,"hash":"zz"}]}]}`, ""},
	{"parent error beats child error", `{"version":1,"amount":5,"descendantBlocks":[{"version":2,"hash":"zz"}]}`, ""},
	{"bad amount digits deep", `{"version":1,"descendantBlocks":[{"version":2,"descendantBlocks":[{"version":3,"amount":"` + strings.Repeat("9", 78) + `"}]}]}`, ""},
	{"bad base64 deep", `{"version":1,"descendantBlocks":[{"version":2,"descendantBlocks":[{"version":3,"data":"!!"}]}]}`, ""},
	{"bad data array deep", `{"version":1,"descendantBlocks":[{"version":2,"data":[1,300]}]}`, ""},
	{"bad momentumAcknowledged deep", `{"version":1,"descendantBlocks":[{"version":2,"momentumAcknowledged":[]}]}`, ""},
	{"bad address deep", `{"version":1,"descendantBlocks":[{"version":2,"address":"z1bad"}]}`, ""},

	// Errors located after a replaced descendant array: the shell is shorter
	// than the block, so these pin that no message depends on byte offsets.
	{"bad hash after descendants", `{"version":1,"descendantBlocks":[{"version":2,"data":"{{bigdata}}"}],"hash":"zz"}`, ""},
	{"hash type error after descendants", `{"version":1,"descendantBlocks":[{"version":2}],"hash":5}`, ""},
	{"bad address after descendants", `{"version":1,"descendantBlocks":[{"version":2,"data":"{{bigdata}}"}],"address":"z1bad"}`, ""},
	{"bad zts after descendants", `{"version":1,"descendantBlocks":[{"version":2}],"tokenStandard":"zts1bad"}`, ""},
	{"bad base64 after descendants", `{"version":1,"descendantBlocks":[{"version":2,"data":"{{bigdata}}"}],"data":"!!"}`, ""},
	{"bad data array after descendants", `{"version":1,"descendantBlocks":[{"version":2}],"data":[300]}`, ""},
	{"bad publicKey after descendants", `{"version":1,"descendantBlocks":[{"version":2}],"publicKey":"!!"}`, ""},
	{"version type error after descendants", `{"version":1,"descendantBlocks":[{"version":2,"data":"{{bigdata}}"}],"version":"x"}`, ""},
	{"uint overflow after descendants", `{"version":1,"descendantBlocks":[{"version":2}],"height":18446744073709551616}`, ""},
	{"nested type error after descendants", `{"version":1,"descendantBlocks":[{"version":2}],"momentumAcknowledged":{"height":"x"}}`, ""},
	{"nested hash error after descendants", `{"version":1,"descendantBlocks":[{"version":2}],"momentumAcknowledged":{"hash":"zz"}}`, ""},
	{"amount error after duplicate descendants", `{"descendantBlocks":[{"version":2}],"version":1,"DescendantBlocks":[{"version":3}],"amount":"` + strings.Repeat("1", 78) + `"}`, ""},
	{"error between duplicate descendants", `{"version":1,"descendantBlocks":[{"version":2,"data":"{{bigdata}}"}],"nonce":5,"descendantBlocks":[{"version":3}]}`, ""},

	// Root shapes and syntax.
	{"root null", `null`, "account block must not be null"},
	{"root null with space", " null ", "account block must not be null"},
	{"root empty", ``, "account block must not be null"},
	{"root array", `[]`, ""},
	{"root string", `"x"`, ""},
	{"root number", `1`, ""},
	{"root bool", `true`, ""},
	{"truncated", `{"version":1,"descendantBlocks":[{"version":2}]`, ""},
	{"trailing tokens", `{"version":1}}`, ""},
	{"trailing comma", `{"version":1,"descendantBlocks":[{"version":2},]}`, ""},
	{"unterminated string", `{"version":1,"descendantBlocks":[{"nonce":"]}]}`, ""},
}

func TestParseIncomingAccountBlockJSONDescendantParityGrid(t *testing.T) {
	for _, tc := range descendantParityCases {
		raw := []byte(descFixture.Replace(tc.raw))
		_, err := requireDescendantParity(t, tc.name, raw)
		if tc.wantErr != "" {
			re, ok := err.(*RPCError)
			if !ok || re.Message != tc.wantErr {
				t.Fatalf("%s: err = %#v, want message %q", tc.name, err, tc.wantErr)
			}
		}
	}
}

// TestParseIncomingAccountBlockJSONDescendantPinnedErrors pins the exact codes
// and messages the P7 suite depends on, independent of the oracle.
func TestParseIncomingAccountBlockJSONDescendantPinnedErrors(t *testing.T) {
	cases := []struct {
		raw  string
		code int
		msg  string
	}{
		{`null`, ErrCodeDefault, "account block must not be null"},
		{`{"version":1,"descendantBlocks":[null]}`, ErrCodeInvalidParams, "invalid argument 0: descendant block must not be null"},
		{`{"version":1,"descendantBlocks":[{}]}`, ErrCodeInvalidParams, "invalid argument 0: descendant block must not be empty"},
		{`{"version":1,"descendantBlocks":{}}`, ErrCodeInvalidParams, "invalid argument 0: cannot unmarshal object into field descendantBlocks"},
		{`{"version":1,"descendantBlocks":[{"version":2,"descendantBlocks":"x"}]}`, ErrCodeInvalidParams, "invalid argument 0: cannot unmarshal string into field descendantBlocks"},
		{`{"version":1,"descendantBlocks":[{"version":2,"amount":5}]}`, ErrCodeInvalidParams, "invalid argument 0: invalid amount: amount must be a base-10 string"},
		{`{"version":1,"descendantBlocks":[{"version":2}]`, ErrCodeInvalidParams, "invalid argument 0: account block JSON invalid or exceeds max depth: jsonx: invalid JSON syntax"},
	}
	for _, tc := range cases {
		_, _, err := parseIncomingAccountBlockJSON([]byte(tc.raw))
		re, ok := err.(*RPCError)
		if !ok || re.Code != tc.code || re.Message != tc.msg {
			t.Fatalf("%s: err = %#v, want {%d %q}", tc.raw, err, tc.code, tc.msg)
		}
	}
}

// descGen produces random block trees mixing valid and malformed members,
// duplicate and case-folded descendantBlocks keys, non-object descendants,
// junk under unknown keys, large values and random whitespace.
type descGen struct {
	r   *rand.Rand
	buf bytes.Buffer
}

var descKeySpellings = []string{
	`"descendantBlocks"`, `"descendant\u0042locks"`, `"\u0064escendantBlocks"`,
	`"DescendantBlocks"`, `"DESCENDANTBLOCKS"`, `"descendantblocks"`,
	`"descendantBloc\u212As"`, "\"de\u017fcendantBlocks\"",
	`"descendant_blocks"`, `"descendantBlock"`,
}

func (g *descGen) ws() {
	switch g.r.IntN(8) {
	case 0:
		g.buf.WriteString(" ")
	case 1:
		g.buf.WriteString("\n\t")
	case 2:
		g.buf.WriteString(" \r\n ")
	}
}

func (g *descGen) pick(opts ...string) string { return opts[g.r.IntN(len(opts))] }

// rare returns true with probability 1/n.
func (g *descGen) rare(n int) bool { return g.r.IntN(n) == 0 }

func (g *descGen) junk(depth int) {
	switch k := g.r.IntN(8); {
	case depth < 3 && k < 2:
		g.buf.WriteByte('{')
		n := g.r.IntN(3)
		for i := 0; i < n; i++ {
			if i > 0 {
				g.buf.WriteByte(',')
			}
			g.ws()
			g.buf.WriteString(g.pick(`"a"`, `"descendantBlocks"`, `"x\"]"`, `"version"`))
			g.ws()
			g.buf.WriteByte(':')
			g.ws()
			g.junk(depth + 1)
			g.ws()
		}
		g.buf.WriteByte('}')
	case depth < 3 && k < 4:
		g.buf.WriteByte('[')
		n := g.r.IntN(3)
		for i := 0; i < n; i++ {
			if i > 0 {
				g.buf.WriteByte(',')
			}
			g.ws()
			g.junk(depth + 1)
			g.ws()
		}
		g.buf.WriteByte(']')
	case k < 6:
		g.buf.WriteString(g.pick(`"]}"`, `"\"{["`, `"\\"`, `"plain"`, `"`+strings.Repeat("q", 70)+`"`))
	default:
		g.buf.WriteString(g.pick(`0`, `-1.5e3`, `true`, `false`, `null`))
	}
}

func (g *descGen) member(key string, value func()) {
	g.ws()
	g.buf.WriteString(key)
	g.ws()
	g.buf.WriteByte(':')
	g.ws()
	value()
	g.ws()
}

func (g *descGen) lit(s string) func() { return func() { g.buf.WriteString(s) } }

func (g *descGen) block(depth int) {
	var members []func()
	add := func(key string, value func()) {
		members = append(members, func() { g.member(key, value) })
	}
	// Mostly-valid scalar fields; each malformed choice is rare.
	add(`"version"`, g.lit(g.pick(`1`, `2`, `3`)))
	if g.rare(40) {
		add(`"version"`, g.lit(g.pick(`"x"`, `-1`, `1.5`, `null`)))
	}
	if g.rare(2) {
		add(`"height"`, g.lit(g.pick(`1`, `7`, `18446744073709551615`)))
	}
	if g.rare(3) {
		add(`"address"`, g.lit(g.pick(`"{{addr}}"`, `"{{addr2}}"`, `"{{addr}}"`, `null`)))
	}
	if g.rare(60) {
		add(`"address"`, g.lit(g.pick(`"z1bad"`, `5`)))
	}
	if g.rare(3) {
		add(`"hash"`, g.lit(g.pick(`"{{hash}}"`, `null`)))
	}
	if g.rare(60) {
		add(`"hash"`, g.lit(g.pick(`"zz"`, `[]`)))
	}
	if g.rare(2) {
		add(`"amount"`, g.lit(g.pick(`"10"`, `"0"`, `"-5"`, `"abc"`, `null`, `"-0"`)))
	}
	if g.rare(50) {
		add(`"amount"`, g.lit(g.pick(`5`, `"`+strings.Repeat("9", 78)+`"`, `{}`)))
	}
	if g.rare(3) {
		add(`"data"`, g.lit(g.pick(`"AQID"`, `"{{bigdata}}"`, `""`, `[1,2]`, `null`)))
	}
	if g.rare(60) {
		add(`"data"`, g.lit(g.pick(`"!!"`, `[300]`, `{}`)))
	}
	if g.rare(4) {
		add(`"nonce"`, g.lit(g.pick(`"0102030405060708"`, `"zz"`, `""`)))
	}
	if g.rare(4) {
		add(`"momentumAcknowledged"`, g.lit(g.pick(`{"hash":"{{hash}}","height":2}`, `null`, `{"height":1,"descendantBlocks":[null]}`)))
	}
	if g.rare(60) {
		add(`"momentumAcknowledged"`, g.lit(g.pick(`[]`, `{"hash":"zz"}`)))
	}
	if g.rare(3) {
		add(g.pick(`"x"`, `"unknown"`, `"x\\\"y"`), func() { g.junk(0) })
	}
	// Descendants, sometimes several times under different spellings.
	if depth < 5 {
		n := 0
		if g.rare(2) {
			n = 1
			if g.rare(6) {
				n += 1 + g.r.IntN(2)
			}
		}
		for i := 0; i < n; i++ {
			key := descKeySpellings[g.r.IntN(len(descKeySpellings))]
			add(key, func() { g.descendants(depth + 1) })
		}
	}
	g.r.Shuffle(len(members), func(i, j int) { members[i], members[j] = members[j], members[i] })
	g.buf.WriteByte('{')
	for i, m := range members {
		if i > 0 {
			g.buf.WriteByte(',')
		}
		m()
	}
	g.buf.WriteByte('}')
}

func (g *descGen) descendants(depth int) {
	switch {
	case g.rare(30):
		g.buf.WriteString(g.pick(`null`, `{}`, `"x"`, `1`, `true`))
		return
	}
	g.buf.WriteByte('[')
	n := g.r.IntN(4)
	for i := 0; i < n; i++ {
		if i > 0 {
			g.buf.WriteByte(',')
		}
		g.ws()
		if g.rare(25) {
			g.buf.WriteString(g.pick(`null`, `{}`, `1`, `"s"`, `[]`, `[{"version":1}]`, `true`, `{"version":0}`))
		} else {
			g.block(depth)
		}
		g.ws()
	}
	g.buf.WriteByte(']')
}

func (g *descGen) document() []byte {
	g.buf.Reset()
	g.ws()
	g.block(0)
	g.ws()
	return []byte(descFixture.Replace(g.buf.String()))
}

const descMutationBytes = "{}[],:\"\\ 0n"

func TestParseIncomingAccountBlockJSONDescendantParityRandom(t *testing.T) {
	g := &descGen{r: rand.New(rand.NewPCG(198, 61))}
	const docs = 3000
	var ok, failed, mutated int
	for i := 0; i < docs; i++ {
		raw := g.document()
		if _, err := requireDescendantParity(t, fmt.Sprintf("random #%d", i), raw); err == nil {
			ok++
		} else {
			failed++
		}
		// Byte-level mutations reach the syntax/depth path and odd shapes.
		for m := 0; m < 2; m++ {
			mut := append([]byte(nil), raw...)
			p := g.r.IntN(len(mut))
			switch g.r.IntN(3) {
			case 0:
				mut = append(mut[:p], mut[p+1:]...)
			case 1:
				mut[p] = descMutationBytes[g.r.IntN(len(descMutationBytes))]
			default:
				mut = append(mut[:p], append([]byte{descMutationBytes[g.r.IntN(len(descMutationBytes))]}, mut[p:]...)...)
			}
			requireDescendantParity(t, fmt.Sprintf("random #%d mutation %d", i, m), mut)
			mutated++
		}
	}
	t.Logf("compared %d generated documents (%d parsed, %d rejected) and %d mutations", docs, ok, failed, mutated)
	if ok < docs/10 || failed < docs/10 {
		t.Fatalf("generator is unbalanced: %d parsed, %d rejected", ok, failed)
	}
}

func FuzzParseIncomingAccountBlockJSONDescendantParity(f *testing.F) {
	for _, tc := range descendantParityCases {
		f.Add([]byte(descFixture.Replace(tc.raw)))
	}
	g := &descGen{r: rand.New(rand.NewPCG(61, 198))}
	for i := 0; i < 32; i++ {
		f.Add(g.document())
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		// The legacy oracle is quadratic, and it has no block budget. Every
		// descendant element takes at least two bytes (itself and a comma or
		// bracket), so 16 KiB holds at most 8,192 and stays under
		// maxIncomingAccountBlocks, where the two parsers must agree.
		if len(raw) > 16<<10 {
			t.Skip("keep inputs small and within the block budget")
		}
		requireDescendantParity(t, "fuzz", raw)
	})
}

// descKeyProbe has the JSON field names of wireBlock, so encoding/json's
// exact-before-folded matching is evaluated against the same name set.
type descKeyProbe struct {
	Version              json.RawMessage   `json:"version"`
	ChainIdentifier      json.RawMessage   `json:"chainIdentifier"`
	BlockType            json.RawMessage   `json:"blockType"`
	Hash                 json.RawMessage   `json:"hash"`
	PreviousHash         json.RawMessage   `json:"previousHash"`
	Height               json.RawMessage   `json:"height"`
	MomentumAcknowledged json.RawMessage   `json:"momentumAcknowledged"`
	Address              json.RawMessage   `json:"address"`
	ToAddress            json.RawMessage   `json:"toAddress"`
	Amount               json.RawMessage   `json:"amount"`
	TokenStandard        json.RawMessage   `json:"tokenStandard"`
	FromBlockHash        json.RawMessage   `json:"fromBlockHash"`
	DescendantBlocks     []json.RawMessage `json:"descendantBlocks"`
	Data                 json.RawMessage   `json:"data"`
	FusedPlasma          json.RawMessage   `json:"fusedPlasma"`
	Difficulty           json.RawMessage   `json:"difficulty"`
	Nonce                json.RawMessage   `json:"nonce"`
	BasePlasma           json.RawMessage   `json:"basePlasma"`
	UsedPlasma           json.RawMessage   `json:"usedPlasma"`
	TotalPlasma          json.RawMessage   `json:"totalPlasma"`
	ChangesHash          json.RawMessage   `json:"changesHash"`
	PublicKey            json.RawMessage   `json:"publicKey"`
	Signature            json.RawMessage   `json:"signature"`
}

// TestIsDescendantBlocksKeyMatchesEncodingJSON checks the key predicate
// against the decoder itself for case, Unicode-fold, escape and delimiter
// variants of every letter of the field name.
func TestIsDescendantBlocksKeyMatchesEncodingJSON(t *testing.T) {
	engineBinds := func(quoted string) bool {
		var p descKeyProbe
		if err := json.Unmarshal([]byte("{"+quoted+":[1]}"), &p); err != nil {
			t.Fatalf("probe %s: %v", quoted, err)
		}
		return p.DescendantBlocks != nil
	}
	check := func(quoted string) {
		t.Helper()
		if got, want := isDescendantBlocksKey([]byte(quoted)), engineBinds(quoted); got != want {
			t.Fatalf("isDescendantBlocksKey(%s) = %v, encoding/json binds = %v", quoted, got, want)
		}
	}
	name := []rune(descendantBlocksField)
	// Kelvin sign, long s, dotted I, dotless i, sharp s, replacement char.
	subst := []rune{'_', '-', ' ', '\u212a', '\u017f', '\u0130', '\u0131', '\u00df', '\ufffd', 'x', '0'}
	for c := 'a'; c <= 'z'; c++ {
		subst = append(subst, c, c-'a'+'A')
	}
	encodings := []func(r rune) string{
		func(r rune) string { return string(r) },
		func(r rune) string { return fmt.Sprintf(`\u%04x`, r) },
		func(r rune) string { return fmt.Sprintf(`\u%04X`, r) },
	}
	for i := range name {
		for _, r := range subst {
			for _, enc := range encodings {
				var sb strings.Builder
				sb.WriteByte('"')
				for j, c := range name {
					if j == i {
						sb.WriteString(enc(r))
					} else {
						sb.WriteRune(c)
					}
				}
				sb.WriteByte('"')
				check(sb.String())
			}
		}
	}
	rng := rand.New(rand.NewPCG(4, 61))
	for n := 0; n < 2000; n++ {
		var sb strings.Builder
		sb.WriteByte('"')
		for _, c := range name {
			if rng.IntN(2) == 0 {
				c = []rune(strings.ToUpper(string(c)))[0]
			}
			if rng.IntN(4) == 0 {
				fmt.Fprintf(&sb, `\u%04x`, c)
			} else {
				sb.WriteRune(c)
			}
		}
		sb.WriteByte('"')
		check(sb.String())
	}
	for _, quoted := range []string{
		`""`, `"descendantBlocks"`, `"descendantBlocksx"`, `"xdescendantBlocks"`, `"descendantBlock"`,
		`"descendant\"Blocks"`, `"descendantBlocks\u0000"`, `"\ud800escendantBlocks"`,
		"\"descendantBlock\xff\"", "\"descendantBlocks\xc0\x80\"", `"descendant\/Blocks"`,
	} {
		check(quoted)
	}
}

// TestSelectedDescendantsUnboundArrayFallback covers the defensive path taken
// when the decoded DescendantBlocks value is not one of the shell markers.
func TestSelectedDescendantsUnboundArrayFallback(t *testing.T) {
	src := newDescendantSource([]byte(`{"descendantBlocks":[{"version":1}]}`))
	cuts := src.descendantArrays(nil, jsonPos{}, len(src.buf))
	if len(cuts) != 1 {
		t.Fatalf("descendantArrays = %v, want one span", cuts)
	}
	for _, decoded := range [][]json.RawMessage{
		{json.RawMessage(`{"version":7}`), json.RawMessage(`null`)},
		{json.RawMessage(`1`)},  // marker index out of range
		{json.RawMessage(`00`)}, // not a marker
		{json.RawMessage(`{"version":7,"descendantBlocks":[{"height":1}]}`)},
	} {
		l := src.selectedDescendants(cuts, decoded)
		if l.count != len(decoded) {
			t.Fatalf("count = %d, want %d", l.count, len(decoded))
		}
		var got []json.RawMessage
		for pos := l.first(); pos.off >= 0; {
			end := l.src.valueEnd(pos)
			got = append(got, json.RawMessage(l.src.buf[pos.off:end.off]))
			pos = l.next(end)
		}
		if !reflect.DeepEqual(got, decoded) {
			t.Fatalf("fallback elements = %q, want %q", got, decoded)
		}
	}
	if l := src.selectedDescendants(cuts, []json.RawMessage{json.RawMessage(`0`)}); l.count != 1 || string(src.buf[l.start.off:l.end]) != `[{"version":1}]` {
		t.Fatalf("marker 0 = %+v, want the cut array", l)
	}
	if l := src.selectedDescendants(nil, nil); !l.empty() {
		t.Fatalf("nil descendants = %+v, want empty", l)
	}
}

// lowerBoundIndex is the reference for jsonPos.idx: the position of the first
// indexed container starting at or after off, found by binary search.
func lowerBoundIndex(index []containerSpan, off int) int {
	i, _ := slices.BinarySearchFunc(index, off, func(c containerSpan, p int) int { return cmp.Compare(c.start, p) })
	return i
}

// TestDescendantSourceValueEnd checks the indexed skip against a plain scan
// for every container of generated documents, that every jsonPos the helpers
// derive carries the exact index position a binary search would find, and
// that truncated input cannot make the helpers panic.
func TestDescendantSourceValueEnd(t *testing.T) {
	g := &descGen{r: rand.New(rand.NewPCG(7, 198))}
	plainEnd := func(buf []byte, pos int) int {
		depth := 0
		for i := pos; i < len(buf); i++ {
			switch buf[i] {
			case '"':
				for i++; buf[i] != '"'; i++ {
					if buf[i] == '\\' {
						i++
					}
				}
			case '{', '[':
				depth++
			case '}', ']':
				if depth--; depth == 0 {
					return i + 1
				}
			}
		}
		return -1
	}
	indexed := 0
	for n := 0; n < 300; n++ {
		raw := g.document()
		if jsonx.CheckDepth(raw, jsonx.MaxDescendantDepth) != nil {
			t.Fatalf("generator produced invalid JSON: %s", raw)
		}
		src := newDescendantSource(raw)
		indexed += len(src.index)
		for i, c := range src.index {
			if i > 0 && src.index[i-1].start >= c.start {
				t.Fatalf("index not sorted: %v", src.index)
			}
			if want := lowerBoundIndex(src.index, c.end); c.next != want {
				t.Fatalf("index[%d].next = %d, want %d in %s", i, c.next, want, raw)
			}
		}
		for i := 0; i < len(raw); i++ {
			switch raw[i] {
			case '"':
				i = jsonStringEnd(raw, i) - 1
			case '{', '[':
				p := jsonPos{off: i, idx: lowerBoundIndex(src.index, i)}
				got := src.valueEnd(p)
				if want := plainEnd(raw, i); got.off != want {
					t.Fatalf("valueEnd(%d) = %d, want %d in %s", i, got.off, want, raw)
				}
				if want := lowerBoundIndex(src.index, got.off); got.idx != want {
					t.Fatalf("valueEnd(%d).idx = %d, want %d in %s", i, got.idx, want, raw)
				}
				if got, want := src.enter(p), lowerBoundIndex(src.index, i+1); got != want {
					t.Fatalf("enter(%d) = %d, want %d in %s", i, got, want, raw)
				}
			}
		}
		// Every position the traversal helpers derive from the root down,
		// through every descendantBlocks array, is exact too.
		var lists []descendantList
		for _, c := range src.descendantArrays(nil, jsonPos{}, len(raw)) {
			lists = append(lists, descendantList{src: src, start: c.start, end: c.end})
		}
		for len(lists) > 0 {
			l := lists[len(lists)-1]
			lists = lists[:len(lists)-1]
			if want := lowerBoundIndex(src.index, l.start.off); l.start.idx != want {
				t.Fatalf("array at %d has idx %d, want %d in %s", l.start.off, l.start.idx, want, raw)
			}
			for pos := l.first(); pos.off >= 0; {
				if want := lowerBoundIndex(src.index, pos.off); pos.idx != want {
					t.Fatalf("element at %d has idx %d, want %d in %s", pos.off, pos.idx, want, raw)
				}
				end := src.valueEnd(pos)
				for _, c := range src.descendantArrays(nil, pos, end.off) {
					lists = append(lists, descendantList{src: src, start: c.start, end: c.end})
				}
				pos = l.next(end)
			}
		}
	}
	if indexed == 0 {
		t.Fatal("no container reached minIndexedContainer; the index path is untested")
	}
	for _, bad := range []string{`{"a":[`, `{"a":"`, `]]}}`, `{"descendantBlocks":[{"x":`, `"\`, `{"descendantBlocks"`, `{"descendantBlocks":`, `{"descendantBlocks":[` + strings.Repeat(`{"a":1},`, 20)} {
		src := newDescendantSource([]byte(bad))
		_ = src.valueEnd(jsonPos{})
		cuts := src.descendantArrays(nil, jsonPos{}, len(bad))
		_ = src.appendShell(nil, 0, len(bad), cuts)
		for _, c := range cuts {
			l := descendantList{src: src, start: c.start, end: c.end}
			for pos := l.first(); pos.off >= 0; pos = l.next(src.valueEnd(pos)) {
				_ = src.descendantArrays(nil, pos, src.valueEnd(pos).off)
			}
		}
	}
}

// deepDescendantPayload nests depth descendant levels, each with a few scalar
// fields, ending in a leaf whose data field carries leafData bytes.
func deepDescendantPayload(depth, leafData int) []byte {
	var b bytes.Buffer
	for i := 0; i < depth; i++ {
		fmt.Fprintf(&b, `{"version":1,"height":%d,"amount":"1","descendantBlocks":[`, i+1)
	}
	b.WriteString(`{"version":1,"data":"`)
	b.WriteString(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x5a}, leafData)))
	b.WriteString(`"}`)
	for i := 0; i < depth; i++ {
		b.WriteString(`]}`)
	}
	return b.Bytes()
}

// wideDescendantPayload is a root with siblings leaf descendants:
// 1+siblings blocks.
func wideDescendantPayload(siblings int) []byte {
	var b bytes.Buffer
	b.WriteString(`{"version":1,"descendantBlocks":[`)
	for i := 0; i < siblings; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"height":%d}`, i+1)
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

// spineDescendantPayload nests levels blocks below the root, each holding two
// leaves and then the next level, and gives the deepest block extra leaves:
// 1+3*levels+extra blocks, nested at most 2*levels+3 deep as JSON.
func spineDescendantPayload(levels, extra int) []byte {
	var b bytes.Buffer
	b.WriteString(`{"version":1`)
	for i := 0; i < levels; i++ {
		b.WriteString(`,"descendantBlocks":[{"height":1},{"height":2},{"version":2`)
	}
	if extra > 0 {
		b.WriteString(`,"descendantBlocks":[`)
		for j := 0; j < extra; j++ {
			if j > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`{"height":3}`)
		}
		b.WriteByte(']')
	}
	b.WriteByte('}')
	for i := 0; i < levels; i++ {
		b.WriteString(`]}`)
	}
	return b.Bytes()
}

// flatDescendantPayload is a root listing n numbers as descendants.
func flatDescendantPayload(n int) []byte {
	b := make([]byte, 0, 40+2*n)
	b = append(b, `{"version":1,"descendantBlocks":[`...)
	for i := 0; i < n; i++ {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, '0')
	}
	return append(b, `]}`...)
}

func descendantDepth(b *nom.AccountBlock) (int, *nom.AccountBlock) {
	depth := 0
	for len(b.DescendantBlocks) == 1 {
		b = b.DescendantBlocks[0]
		depth++
	}
	return depth, b
}

// countBlocks returns the number of blocks in the tree rooted at b.
func countBlocks(b *nom.AccountBlock) int {
	n := 0
	for stack := []*nom.AccountBlock{b}; len(stack) > 0; {
		cur := stack[len(stack)-1]
		stack = append(stack[:len(stack)-1], cur.DescendantBlocks...)
		n++
	}
	return n
}

const descendantBudgetMessage = "invalid argument 0: descendantBlocks exceeds max total blocks 10000"

func requireDescendantBudgetError(t *testing.T, name string, err error) {
	t.Helper()
	if re, ok := err.(*RPCError); !ok || re.Code != ErrCodeInvalidParams || re.Message != descendantBudgetMessage {
		t.Fatalf("%s: err = %#v, want {%d %q}", name, err, ErrCodeInvalidParams, descendantBudgetMessage)
	}
}

// TestParseIncomingAccountBlockJSONDescendantBudget pins the request-wide
// block budget: a tree of exactly maxIncomingAccountBlocks blocks, the root
// included, parses, and one more block is refused with -32602, whether it
// widens the root's list or hangs off the deepest block of a nested tree.
func TestParseIncomingAccountBlockJSONDescendantBudget(t *testing.T) {
	if want := " " + strconv.Itoa(maxIncomingAccountBlocks); !strings.HasSuffix(descendantBudgetMessage, want) {
		t.Fatalf("budget message %q does not name maxIncomingAccountBlocks (%d)", descendantBudgetMessage, maxIncomingAccountBlocks)
	}
	// 3,333 levels of 3 blocks plus the root: the budget is reached 3,334
	// frames down, far below where the root's list was charged.
	const levels = (maxIncomingAccountBlocks - 1) / 3
	cases := []struct {
		name   string
		raw    []byte
		blocks int
	}{
		{"wide at limit", wideDescendantPayload(maxIncomingAccountBlocks - 1), maxIncomingAccountBlocks},
		{"wide over limit", wideDescendantPayload(maxIncomingAccountBlocks), maxIncomingAccountBlocks + 1},
		{"nested at limit", spineDescendantPayload(levels, 0), maxIncomingAccountBlocks},
		{"nested over limit", spineDescendantPayload(levels, 1), maxIncomingAccountBlocks + 1},
	}
	for _, tc := range cases {
		if err := jsonx.CheckDepth(tc.raw, jsonx.MaxDescendantDepth); err != nil {
			t.Fatalf("%s: fixture fails the depth check: %v", tc.name, err)
		}
		blk, _, err := parseIncomingAccountBlockJSON(tc.raw)
		if tc.blocks > maxIncomingAccountBlocks {
			requireDescendantBudgetError(t, tc.name, err)
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if n := countBlocks(blk); n != tc.blocks {
			t.Fatalf("%s: parsed %d blocks, want %d", tc.name, n, tc.blocks)
		}
	}

	// The budget counts listed elements, whatever they are, and is charged
	// before any of them is parsed: 2^18 numbers are refused by the budget,
	// not by the first element's type error after a 2 MiB child slice.
	_, _, err := parseIncomingAccountBlockJSON(flatDescendantPayload(1 << 18))
	requireDescendantBudgetError(t, "flat", err)

	// It is charged when a frame is popped, so errors the traversal reaches
	// first still win, exactly as in the parser without a budget: here the
	// root's second child is parsed before the first child's oversized list.
	over := strings.Repeat(`{"height":1},`, maxIncomingAccountBlocks) + `{"height":1}`
	raw := []byte(`{"version":1,"descendantBlocks":[{"version":2,"descendantBlocks":[` + over + `]},{"version":3,"hash":"zz"}]}`)
	_, err = requireDescendantParity(t, "sibling error before budget", raw)
	if re, ok := err.(*RPCError); !ok || re.Code != ErrCodeInvalidParams || re.Message == descendantBudgetMessage {
		t.Fatalf("sibling error before budget: err = %#v, want the hash error", err)
	}
	_, _, err = parseIncomingAccountBlockJSON([]byte(`{"version":1,"descendantBlocks":[{"version":2,"descendantBlocks":[` + over + `]},{"version":3}]}`))
	requireDescendantBudgetError(t, "budget after valid siblings", err)
}

// TestParseIncomingAccountBlockJSONDescendantLookupWorkIsLinear counts the
// index reads and rescanned bytes spent skipping containers
// (descendantSource.work) as the number of siblings doubles from 250 to
// 4,000. Every sibling, its descendant list and its grandchild are big enough
// to be indexed, so the count is lookups alone: five per sibling with O(1)
// lookups. A search of the index per lookup would add about log2(index size)
// reads to each, growing the cost per sibling by about 40% over this range.
func TestParseIncomingAccountBlockJSONDescendantLookupWorkIsLinear(t *testing.T) {
	data := strings.Repeat("A", 64)
	work := func(siblings int) int {
		var b bytes.Buffer
		b.WriteString(`{"version":1,"descendantBlocks":[`)
		for i := 0; i < siblings; i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `{"version":1,"height":%d,"data":"%s","descendantBlocks":[{"version":2,"data":"%s"}]}`, i+1, data, data)
		}
		b.WriteString(`]}`)
		raw := b.Bytes()
		if err := jsonx.CheckDepth(raw, jsonx.MaxDescendantDepth); err != nil {
			t.Fatalf("%d siblings: %v", siblings, err)
		}
		src := newDescendantSource(raw)
		blk, _, err := parseAccountBlockTree(src)
		if err != nil {
			t.Fatalf("%d siblings: %v", siblings, err)
		}
		if n := countBlocks(blk); n != 1+2*siblings {
			t.Fatalf("%d siblings: parsed %d blocks, want %d", siblings, n, 1+2*siblings)
		}
		if src.work < 5*siblings {
			t.Fatalf("%d siblings: work %d, want >= %d: the indexed path was not taken", siblings, src.work, 5*siblings)
		}
		return src.work
	}
	sizes := []int{250, 500, 1000, 2000, 4000}
	works := make([]int, len(sizes))
	for i, n := range sizes {
		works[i] = work(n)
		if i == 0 {
			continue
		}
		if ratio := float64(works[i]) / float64(works[i-1]); ratio > 2.2 {
			t.Fatalf("lookup work grew %.3f× from %d to %d siblings (%d -> %d), want <= 2.2×", ratio, sizes[i-1], n, works[i-1], works[i])
		}
	}
	last := len(sizes) - 1
	perFirst := float64(works[0]) / float64(sizes[0])
	perLast := float64(works[last]) / float64(sizes[last])
	t.Logf("lookup work %v for %v siblings: %.3f per sibling at %d, %.3f at %d", works, sizes, perFirst, sizes[0], perLast, sizes[last])
	if perLast > 1.1*perFirst {
		t.Fatalf("lookup work per sibling grew from %.3f to %.3f over a %d× range: lookups are not O(1)", perFirst, perLast, sizes[last]/sizes[0])
	}
}

// descAllocBudget is a generous linear allocation bound: a few bytes per
// input byte plus a few KiB per parsed block (the block structs and one
// decode each; more under -race, where sync.Pool drops items). The quadratic
// parser exceeded it by orders of magnitude on every nested payload here.
func descAllocBudget(inputBytes, blocks int) int64 {
	perBlock := 4 << 10
	if internalRaceDetectorEnabled {
		perBlock = 16 << 10
	}
	return int64(4*inputBytes + perBlock*blocks)
}

// allocPerParse returns the bytes one parseIncomingAccountBlockJSON call on
// raw allocates, averaged by testing.Benchmark over many calls.
func allocPerParse(t *testing.T, raw []byte) int64 {
	t.Helper()
	res := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_, _, _ = parseIncomingAccountBlockJSON(raw)
		}
	})
	if res.N == 0 {
		t.Fatal("testing.Benchmark ran no iterations")
	}
	return res.AllocedBytesPerOp()
}

// TestParseIncomingAccountBlockJSONDescendantAllocScalesLinearly is the
// LUP-198 complexity regression, measured in bytes allocated per parse rather
// than wall time: doubling nesting depth and leaf size must about double it
// (the per-level-copy parser quadrupled it), and a list over the block budget
// is refused without allocating its child slice. Inputs stay under 200 KiB;
// the full-size 4.3 MiB payload and timings are in the benchmarks.
func TestParseIncomingAccountBlockJSONDescendantAllocScalesLinearly(t *testing.T) {
	const levels = 1000
	half := deepDescendantPayload(levels, 16<<10)
	full := deepDescendantPayload(2*levels, 32<<10)
	for _, raw := range [][]byte{half, full} {
		if _, _, err := parseIncomingAccountBlockJSON(raw); err != nil {
			t.Fatalf("parse: %v", err)
		}
	}
	halfAlloc, fullAlloc := allocPerParse(t, half), allocPerParse(t, full)
	t.Logf("depth %d (%d bytes): %d B/op; depth %d (%d bytes): %d B/op", levels, len(half), halfAlloc, 2*levels, len(full), fullAlloc)
	if ratio := float64(fullAlloc) / float64(halfAlloc); ratio > 2.2 {
		t.Fatalf("allocation grew %.2f× when depth and size doubled, want <= 2.2×: descendant parsing is no longer linear", ratio)
	}
	if limit := descAllocBudget(len(full), 2*levels+1); fullAlloc > limit {
		t.Fatalf("allocated %d bytes per parse for %d input bytes, want <= %d", fullAlloc, len(full), limit)
	}

	// 2^18 listed elements would need a 2 MiB child slice (80 KiB even with
	// counting capped at the budget); the budget refuses them first, so the
	// parse allocates only fixed-size scratch.
	flat := flatDescendantPayload(1 << 18)
	alloc := allocPerParse(t, flat)
	t.Logf("refusing %d listed descendants (%d bytes): %d B/op", 1<<18, len(flat), alloc)
	if alloc > 64<<10 {
		t.Fatalf("refusing %d listed descendants allocated %d bytes per parse, want <= 64 KiB", 1<<18, alloc)
	}
}

// TestParseIncomingAccountBlockJSONDeepDescendants parses the deepest chain
// the depth check admits, checking every level; one level more is refused by
// the depth check before any block is parsed.
func TestParseIncomingAccountBlockJSONDeepDescendants(t *testing.T) {
	// 1 root object + 2 containers per level must stay within jsonx.MaxDescendantDepth.
	const maxLevels = (jsonx.MaxDescendantDepth - 1) / 2
	raw := deepDescendantPayload(maxLevels, 1<<10)
	blk, _, err := parseIncomingAccountBlockJSON(raw)
	if err != nil {
		t.Fatalf("depth %d: %v", maxLevels, err)
	}
	if d, leaf := descendantDepth(blk); d != maxLevels || len(leaf.Data) != 1<<10 || leaf.Data[0] != 0x5a {
		t.Fatalf("parsed depth %d with %d leaf bytes, want %d and %d", d, len(leaf.Data), maxLevels, 1<<10)
	}
	for level, b := 0, blk; level < maxLevels; level, b = level+1, b.DescendantBlocks[0] {
		if b.Height != uint64(level+1) || b.Version != 1 {
			t.Fatalf("level %d: height %d, version %d", level, b.Height, b.Version)
		}
	}

	tooDeep := deepDescendantPayload(maxLevels+1, 0)
	_, _, err = parseIncomingAccountBlockJSON(tooDeep)
	if re, ok := err.(*RPCError); !ok || re.Code != ErrCodeInvalidParams || re.Message != "invalid argument 0: account block JSON invalid or exceeds max depth: jsonx: maximum JSON nesting depth exceeded" {
		t.Fatalf("depth %d: err = %#v, want the max-depth -32602", maxLevels+1, err)
	}
}

// wideDescendantTree builds siblings chains of levels blocks under one root,
// each ending in a leaf with leafBytes of data: 1+siblings*(levels+1) blocks.
func wideDescendantTree(siblings, levels, leafBytes int) []byte {
	var b bytes.Buffer
	b.WriteString(`{"version":1,"descendantBlocks":[`)
	leaf := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, leafBytes))
	for i := 0; i < siblings; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		for j := 0; j < levels; j++ {
			fmt.Fprintf(&b, `{"version":1,"height":%d,"descendantBlocks":[`, i)
		}
		b.WriteString(`{"version":2,"data":"` + leaf + `"}`)
		b.WriteString(strings.Repeat(`]}`, levels))
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

// TestParseIncomingAccountBlockJSONWideDescendantTree parses 240 siblings,
// each a 40-level chain ending in a 512-byte leaf (9,841 blocks, just under
// the budget), and checks every chain.
func TestParseIncomingAccountBlockJSONWideDescendantTree(t *testing.T) {
	const siblings, levels = 240, 40
	blk, _, err := parseIncomingAccountBlockJSON(wideDescendantTree(siblings, levels, 512))
	if err != nil {
		t.Fatal(err)
	}
	if n := countBlocks(blk); n != 1+siblings*(levels+1) {
		t.Fatalf("parsed %d blocks, want %d", n, 1+siblings*(levels+1))
	}
	if len(blk.DescendantBlocks) != siblings {
		t.Fatalf("%d children, want %d", len(blk.DescendantBlocks), siblings)
	}
	for i, chain := range blk.DescendantBlocks {
		d, leafBlk := descendantDepth(chain)
		if chain.Height != uint64(i) || d != levels || leafBlk.Version != 2 || len(leafBlk.Data) != 512 {
			t.Fatalf("chain %d: height %d, depth %d, leaf version %d with %d bytes", i, chain.Height, d, leafBlk.Version, len(leafBlk.Data))
		}
	}
}

// BenchmarkParseIncomingAccountBlockJSONDeepDescendants is the LUP-198
// payload: 4,900 nested descendant levels around a 3 MiB leaf, 4.3 MiB on the
// wire (under the 5 MiB HTTP body cap). The per-level-copy parser took about
// 14 s and allocated 20 GiB per parse; the linear one takes tens of
// milliseconds and allocates about three times the input.
func BenchmarkParseIncomingAccountBlockJSONDeepDescendants(b *testing.B) {
	const depth, leafData = 4900, 3 << 20
	raw := deepDescendantPayload(depth, leafData)
	blk, _, err := parseIncomingAccountBlockJSON(raw)
	if err != nil {
		b.Fatal(err)
	}
	if d, leaf := descendantDepth(blk); d != depth || len(leaf.Data) != leafData {
		b.Fatalf("parsed depth %d with %d leaf bytes, want %d and %d", d, len(leaf.Data), depth, leafData)
	}
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := parseIncomingAccountBlockJSON(raw); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkParseIncomingAccountBlockJSONDescendantBudget parses trees at the
// block budget in wide, nested and chained shapes, and refuses a 4 MiB list
// of 2^21 descendants.
func BenchmarkParseIncomingAccountBlockJSONDescendantBudget(b *testing.B) {
	for _, bc := range []struct {
		name    string
		raw     []byte
		wantErr bool
	}{
		{"wide", wideDescendantPayload(maxIncomingAccountBlocks - 1), false},
		{"nested", spineDescendantPayload((maxIncomingAccountBlocks-1)/3, 0), false},
		{"chains", wideDescendantTree(240, 40, 512), false},
		{"over budget", flatDescendantPayload(2 << 20), true},
	} {
		b.Run(bc.name, func(b *testing.B) {
			b.SetBytes(int64(len(bc.raw)))
			b.ReportAllocs()
			for b.Loop() {
				if _, _, err := parseIncomingAccountBlockJSON(bc.raw); (err != nil) != bc.wantErr {
					b.Fatalf("err = %v, want error %v", err, bc.wantErr)
				}
			}
		})
	}
}

func BenchmarkParseIncomingAccountBlockJSONTypicalBlock(b *testing.B) {
	raw := []byte(descFixture.Replace(`{"version":1,"chainIdentifier":1,"blockType":2,"hash":"{{hash}}","previousHash":"{{hash}}","height":7,"momentumAcknowledged":{"hash":"{{hash}}","height":9},"address":"{{addr}}","toAddress":"{{addr2}}","amount":"100000000","tokenStandard":"{{zts}}","fromBlockHash":"{{hash}}","descendantBlocks":[],"data":"","fusedPlasma":21000,"difficulty":0,"nonce":"0000000000000000","basePlasma":21000,"usedPlasma":21000,"changesHash":"{{hash}}","publicKey":"AQID","signature":"AQID"}`))
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := parseIncomingAccountBlockJSON(raw); err != nil {
			b.Fatal(err)
		}
	}
}

// legacyParseIncomingAccountBlockJSON is parseIncomingAccountBlockJSON as of
// 124b4ce, before LUP-198, kept verbatim as the parity oracle. It is
// quadratic in nesting depth; only call it on small inputs.
func legacyParseIncomingAccountBlockJSON(raw json.RawMessage) (*nom.AccountBlock, bool, error) {
	if isJSONNull(raw) {
		// P7-13: publishRawTransaction([null]) decodes nil *AccountBlock and
		// returns -32000 from the handler rather than -32602.
		return nil, false, &RPCError{Code: ErrCodeDefault, Message: "account block must not be null"}
	}
	if err := jsonx.CheckDepth(raw, jsonx.MaxDescendantDepth); err != nil {
		return nil, false, &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("invalid argument 0: account block JSON invalid or exceeds max depth: %v", err)}
	}

	type wireHashHeight struct {
		Hash   types.Hash `json:"hash"`
		Height uint64     `json:"height"`
	}

	type wireBlock struct {
		Version              uint64                   `json:"version"`
		ChainIdentifier      uint64                   `json:"chainIdentifier"`
		BlockType            uint64                   `json:"blockType"`
		Hash                 types.Hash               `json:"hash"`
		PreviousHash         types.Hash               `json:"previousHash"`
		Height               uint64                   `json:"height"`
		MomentumAcknowledged *wireHashHeight          `json:"momentumAcknowledged"`
		Address              types.Address            `json:"address"`
		ToAddress            types.Address            `json:"toAddress"`
		Amount               incomingAmount           `json:"amount"`
		TokenStandard        types.ZenonTokenStandard `json:"tokenStandard"`
		FromBlockHash        types.Hash               `json:"fromBlockHash"`
		DescendantBlocks     []json.RawMessage        `json:"descendantBlocks"`
		Data                 B64Bytes                 `json:"data"`
		FusedPlasma          uint64                   `json:"fusedPlasma"`
		Difficulty           uint64                   `json:"difficulty"`
		Nonce                string                   `json:"nonce"`
		BasePlasma           uint64                   `json:"basePlasma"`
		UsedPlasma           uint64                   `json:"usedPlasma"`
		TotalPlasma          uint64                   `json:"totalPlasma"`
		ChangesHash          types.Hash               `json:"changesHash"`
		PublicKey            NullableB64Bytes         `json:"publicKey"`
		Signature            NullableB64Bytes         `json:"signature"`
	}

	parseOne := func(rawItem json.RawMessage) (*nom.AccountBlock, []json.RawMessage, bool, error) {
		var w wireBlock
		if err := json.Unmarshal(rawItem, &w); err != nil {
			var re *RPCError
			if errors.As(err, &re) {
				return nil, nil, false, re
			}
			return nil, nil, false, &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("invalid argument 0: %s", sanitizeJSONErr(err))}
		}
		blk := &nom.AccountBlock{
			Version:         w.Version,
			ChainIdentifier: w.ChainIdentifier,
			BlockType:       w.BlockType,
			Hash:            w.Hash,
			PreviousHash:    w.PreviousHash,
			Height:          w.Height,
			Address:         w.Address,
			ToAddress:       w.ToAddress,
			Amount:          w.Amount.val,
			TokenStandard:   w.TokenStandard,
			FromBlockHash:   w.FromBlockHash,
			Data:            []byte(w.Data),
			FusedPlasma:     w.FusedPlasma,
			Difficulty:      w.Difficulty,
			BasePlasma:      w.BasePlasma,
			TotalPlasma:     w.UsedPlasma,
			ChangesHash:     w.ChangesHash,
			PublicKey:       []byte(w.PublicKey),
			Signature:       []byte(w.Signature),
		}
		if blk.TotalPlasma == 0 && w.TotalPlasma != 0 {
			blk.TotalPlasma = w.TotalPlasma
		}
		if w.MomentumAcknowledged != nil {
			blk.MomentumAcknowledged.Hash = w.MomentumAcknowledged.Hash
			blk.MomentumAcknowledged.Height = w.MomentumAcknowledged.Height
		}
		if w.Nonce != "" {
			// P7-36: tolerate non-hex nonce strings by zeroing so verifier runs cleanly.
			if parsedNonce, nErr := nom.ParseNonce(w.Nonce); nErr == nil {
				blk.Nonce = parsedNonce
			}
		}
		return blk, w.DescendantBlocks, w.Amount.negative, nil
	}

	root, rootDescs, rootNeg, err := parseOne(raw)
	if err != nil {
		return nil, false, err
	}

	type frame struct {
		parent *nom.AccountBlock
		descs  []json.RawMessage
		depth  int
	}
	stack := make([]frame, 0, 8)
	if len(rootDescs) > 0 {
		stack = append(stack, frame{parent: root, descs: rootDescs, depth: 1})
	}
	for len(stack) > 0 {
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if top.depth > jsonx.MaxDescendantDepth {
			return nil, false, &RPCError{Code: ErrCodeInvalidParams, Message: "invalid argument 0: descendantBlocks exceeds max depth 10000"}
		}
		top.parent.DescendantBlocks = make([]*nom.AccountBlock, 0, len(top.descs))
		for _, rawDesc := range top.descs {
			if isJSONNull(rawDesc) {
				return nil, false, &RPCError{Code: ErrCodeInvalidParams, Message: "invalid argument 0: descendant block must not be null"}
			}
			child, grandDescs, _, err := parseOne(rawDesc)
			if err != nil {
				return nil, false, err
			}
			if child.Address == types.ZeroAddress && child.Hash == types.ZeroHash && child.BlockType == 0 && child.Height == 0 && child.Version == 0 {
				return nil, false, &RPCError{Code: ErrCodeInvalidParams, Message: "invalid argument 0: descendant block must not be empty"}
			}
			top.parent.DescendantBlocks = append(top.parent.DescendantBlocks, child)
			if len(grandDescs) > 0 {
				stack = append(stack, frame{parent: child, descs: grandDescs, depth: top.depth + 1})
			}
		}
	}
	return root, rootNeg, nil
}
