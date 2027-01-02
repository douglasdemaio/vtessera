package assess

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mr-tron/base58"

	"github.com/douglasdemaio/vtessera/internal/attest"
)

func testKey(t *testing.T) *attest.SigningKey {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := attest.NewSigningKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func writeKeyFile(t *testing.T, dir string) (path string, key *attest.SigningKey) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err = attest.NewSigningKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	kf := KeyFile{PrivateKeyBase64: base64.StdEncoding.EncodeToString(priv), PublicKeyBase58: base58.Encode(priv.Public().(ed25519.PublicKey)), CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	b, _ := json.Marshal(kf)
	path = filepath.Join(dir, "key.json")
	if err := os.WriteFile(path, append(b, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	return path, key
}

func mustSuiteInvoice(t *testing.T) Suite {
	t.Helper()
	s, err := SuiteByName("invoice-json")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func seed32() []byte {
	b := make([]byte, 32)
	for i := range b {
		b[i] = byte(i + 1)
	}
	return b
}

func mustInt64(t *testing.T, s string) int64 {
	t.Helper()
	var v int64
	if _, err := fmt.Sscan(strings.TrimSpace(s), &v); err != nil {
		t.Fatalf("int %q: %v", s, err)
	}
	return v
}
func mustCents(t *testing.T, s string) int64 {
	t.Helper()
	s = strings.TrimSpace(s)
	parts := strings.SplitN(s, ".", 2)
	whole := mustInt64(t, parts[0])
	if len(parts) == 1 {
		return whole * 100
	}
	frac := parts[1]
	for len(frac) < 2 {
		frac += "0"
	}
	if len(frac) > 2 {
		frac = frac[:2]
	}
	var f int64
	fmt.Sscan(frac, &f)
	return whole*100 + f
}

func TestSameSeedProducesSameSuiteAndTotalsAddUp(t *testing.T) {
	s := mustSuiteInvoice(t)
	a, err := s.Generate(seed32(), 10, 40)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Generate(seed32(), 10, 40)
	if err != nil {
		t.Fatal(err)
	}
	if len(a) != 50 || len(b) != 50 {
		t.Fatalf("counts = %d %d", len(a), len(b))
	}
	var pub, priv int
	seen := map[string]bool{}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Public != b[i].Public || a[i].Prompt != b[i].Prompt || string(a[i].Expected) != string(b[i].Expected) {
			t.Fatalf("case %d differs", i)
		}
		if seen[a[i].ID] {
			t.Fatalf("duplicate case id %s", a[i].ID)
		}
		seen[a[i].ID] = true
		if a[i].Public {
			pub++
		} else {
			priv++
		}
		var got map[string]any
		if err := json.Unmarshal(a[i].Expected, &got); err != nil {
			t.Fatal(err)
		}
		items, ok := got["line_items"].([]any)
		if !ok || len(items) == 0 {
			t.Fatalf("case %s missing line_items", a[i].ID)
		}
	}
	if pub != 10 || priv != 40 {
		t.Fatalf("public/private = %d/%d", pub, priv)
	}
}

func TestInvoiceTotalsAlwaysAddUp(t *testing.T) {
	s := mustSuiteInvoice(t)
	cases, err := s.Generate(seed32(), 5, 5)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		var inv struct {
			LineItems []struct {
				Quantity  string `json:"quantity"`
				UnitPrice string `json:"unit_price"`
				LineTotal string `json:"line_total"`
			} `json:"line_items"`
			Subtotal string `json:"subtotal"`
			Tax      string `json:"tax"`
			Total    string `json:"total"`
		}
		if err := json.Unmarshal(c.Expected, &inv); err != nil {
			t.Fatal(err)
		}
		var sum int64
		for _, li := range inv.LineItems {
			q := mustInt64(t, li.Quantity)
			u := mustCents(t, li.UnitPrice)
			lt := mustCents(t, li.LineTotal)
			if q*u != lt {
				t.Fatalf("case %s line total mismatch", c.ID)
			}
			sum += lt
		}
		subtotal := mustCents(t, inv.Subtotal)
		tax := mustCents(t, inv.Tax)
		total := mustCents(t, inv.Total)
		if sum != subtotal || subtotal+tax != total {
			t.Fatalf("case %s totals mismatch sum=%d subtotal=%d tax=%d total=%d", c.ID, sum, subtotal, tax, total)
		}
	}
}

func TestGradingRules(t *testing.T) {
	s := mustSuiteInvoice(t)
	cases, err := s.Generate(seed32(), 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	expected := cases[0].Expected

	pass, err := s.Grade(expected, string(expected))
	if err != nil || pass.Outcome != "pass" {
		t.Fatalf("exact match: %+v err=%v", pass, err)
	}
	fenced, err := s.Grade(expected, "```json\n"+string(expected)+"\n```\n")
	if err != nil || fenced.Outcome != "pass" || !fenced.CodeFence {
		t.Fatalf("fenced: %+v err=%v", fenced, err)
	}
	controlled := []byte(`{"invoice_number":"INV-1","issue_date":"2026-01-02","currency":"USD","seller_name":"S","buyer_name":"B","line_items":[{"description":"x","quantity":"1","unit_price":"10.00","line_total":"10.00"}],"subtotal":"10.00","tax":"0.00","total":"10.00"}`)
	alt := []byte(`{"invoice_number":"INV-1","issue_date":"2026-01-02","currency":"USD","seller_name":"S","buyer_name":"B","line_items":[{"description":"x","quantity":"1","unit_price":"10","line_total":"10"}],"subtotal":"10","tax":"0","total":"10"}`)
	g, err := s.Grade(controlled, string(alt))
	if err != nil || g.Outcome != "pass" {
		t.Fatalf("trailing zeros: %+v err=%v", g, err)
	}

	bad := []struct {
		name   string
		answer string
	}{
		{"wrong type", `{"invoice_number":1}`},
		{"duplicate key", `{"invoice_number":"INV-1","invoice_number":"INV-2"}`},
		{"extra prose", "Here you go:\n" + string(expected)},
		{"missing key", `{"invoice_number":"INV-1"}`},
		{"extra key", string(expected[:len(expected)-1]) + `,"extra":"x"}`},
		{"unknown field in item", `{"invoice_number":"INV-1","issue_date":"2026-01-02","currency":"USD","seller_name":"S","buyer_name":"B","line_items":[{"description":"x","quantity":"1","unit_price":"10","line_total":"10","extra":"x"}],"subtotal":"10","tax":"0","total":"10"}`},
		{"not json", "not json"},
		{"wrong value", strings.Replace(string(controlled), `"INV-1"`, `"INV-2"`, 1)},
	}
	for _, tc := range bad {
		g, err := s.Grade(controlled, tc.answer)
		if err != nil {
			t.Fatalf("%s: err=%v", tc.name, err)
		}
		if g.Outcome != "fail" {
			t.Fatalf("%s: got %+v", tc.name, g)
		}
	}
}
