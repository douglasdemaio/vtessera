package assess

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"time"
)

// InvoiceSuite is the invoice-json task family, version 1.
//
// All names, products and document numbers are invented. No real company,
// person, address or bank detail appears in a generated case.
type InvoiceSuite struct{}

func (InvoiceSuite) ID() string      { return "invoice-json" }
func (InvoiceSuite) Version() string { return "1" }

var invoiceDecimalFields = fieldSet("quantity", "unit_price", "line_total", "subtotal", "tax", "total")

func (InvoiceSuite) Grade(expected json.RawMessage, answer string) (Grade, error) {
	return gradeJSON(expected, answer, invoiceDecimalFields)
}

func (InvoiceSuite) Generate(seed []byte, publicCount, privateCount int) ([]Case, error) {
	if len(seed) < 16 {
		return nil, fmt.Errorf("seed must be at least 16 bytes, got %d", len(seed))
	}
	if publicCount < 0 || privateCount < 0 || publicCount+privateCount == 0 {
		return nil, fmt.Errorf("case counts must be non-negative and total at least one")
	}
	cases := make([]Case, 0, publicCount+privateCount)
	for _, group := range []struct {
		name  string
		count int
		pub   bool
	}{{"public", publicCount, true}, {"private", privateCount, false}} {
		for i := 0; i < group.count; i++ {
			r := rngFor(seed, group.name, i)
			data := generateInvoice(r)
			if err := data.check(); err != nil {
				return nil, err
			}
			expected, err := json.Marshal(data.expected())
			if err != nil {
				return nil, err
			}
			cases = append(cases, Case{
				ID:       fmt.Sprintf("invoice-json:v1:%s:%03d", group.name, i+1),
				Public:   group.pub,
				Prompt:   renderInvoiceCase(data, r),
				Expected: expected,
			})
		}
	}
	return cases, nil
}

// rngFor derives an independent deterministic stream per case from the seed,
// so adding cases never changes the earlier ones.
func rngFor(seed []byte, group string, index int) *rand.Rand {
	h := sha256.New()
	_, _ = h.Write([]byte("vtessera/assess/invoice-json/v1"))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(seed)
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(group))
	_, _ = h.Write([]byte{0})
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(index))
	_, _ = h.Write(buf[:])
	sum := h.Sum(nil)
	return rand.New(rand.NewSource(int64(binary.BigEndian.Uint64(sum[:8]))))
}

var (
	sellerFirst = []string{"Nordlicht", "Kiesel", "Morgentau", "Feldweg", "Lindenbach", "Hafenlicht", "Bergfink", "Tannenweg", "Ahornbach", "Sternhafer"}
	sellerLast  = []string{"Werkstatt", "Atelier", "Büro", "Service", "Logistik", "Handel", "Verlag", "Schreinerei"}
	itemNames   = []string{
		"Recycled paper notebooks", "Stainless steel fasteners", "Cedar shelf boards",
		"Wool felt pads", "Ceramic drawer knobs", "Linen binding tape",
		"Brass hinge set", "Beeswax polish", "Glass storage jars", "Cork insulation sheets",
		"Aluminium label plates", "Cotton work gloves", "Birch dowel rods",
		"Notizbücher aus Recyclingpapier", "Edelstahl-Befestigungsteile", "Schichtholz-Böden",
		"Wollfilz-Unterlagen", "Keramik-Griffe", "Leinenbindeband",
	}
	currencies = []string{"USD", "EUR", "GBP", "CHF", "CAD"}
	taxRates   = []int64{0, 750, 1000, 1900} // basis points
	notes      = []string{
		"Thank you for your business.",
		"Vielen Dank für Ihren Auftrag.",
		"Please quote the invoice number on any correspondence.",
		"Bitte geben Sie bei Rückfragen die Rechnungsnummer an.",
	}
)

type invoiceLine struct {
	Description string
	Quantity    int64
	UnitCents   int64
	LineCents   int64
}

type invoiceData struct {
	InvoiceNumber string
	IssueDate     time.Time
	Currency      string
	SellerName    string
	BuyerName     string
	PONumber      string
	Note          string
	Lines         []invoiceLine
	SubtotalCents int64
	TaxRateBps    int64
	TaxCents      int64
	TotalCents    int64
	German        bool
	Layout        int
	DateStyle     int
	NumberStyle   int
}

func generateInvoice(r *rand.Rand) invoiceData {
	// Day is always 13..28 so every rendered date style is unambiguous.
	day := 13 + r.Intn(16)
	month := time.Month(1 + r.Intn(12))
	year := 2025 + r.Intn(3)

	d := invoiceData{
		InvoiceNumber: fmt.Sprintf("INV-%d-%04d", year, 1000+r.Intn(9000)),
		IssueDate:     time.Date(year, month, day, 0, 0, 0, 0, time.UTC),
		Currency:      currencies[r.Intn(len(currencies))],
		SellerName:    sellerFirst[r.Intn(len(sellerFirst))] + " " + sellerLast[r.Intn(len(sellerLast))],
		BuyerName:     sellerFirst[r.Intn(len(sellerFirst))] + " " + sellerLast[r.Intn(len(sellerLast))],
		PONumber:      fmt.Sprintf("PO-%05d", 10000+r.Intn(90000)),
		Note:          notes[r.Intn(len(notes))],
		TaxRateBps:    taxRates[r.Intn(len(taxRates))],
		German:        r.Intn(2) == 1,
		Layout:        r.Intn(4),
		DateStyle:     r.Intn(5),
		NumberStyle:   r.Intn(3),
	}
	if d.SellerName == d.BuyerName {
		d.BuyerName = sellerFirst[r.Intn(len(sellerFirst))] + " " + sellerLast[(r.Intn(len(sellerLast))+1)%len(sellerLast)]
	}
	n := 1 + r.Intn(5)
	for i := 0; i < n; i++ {
		qty := int64(1 + r.Intn(9))
		unit := int64(500 + r.Intn(249501)) // 5.00 to 2500.00
		d.Lines = append(d.Lines, invoiceLine{
			Description: itemNames[r.Intn(len(itemNames))],
			Quantity:    qty,
			UnitCents:   unit,
			LineCents:   qty * unit,
		})
		d.SubtotalCents += qty * unit
	}
	// Half-up rounding, all integer cents.
	d.TaxCents = (d.SubtotalCents*d.TaxRateBps + 5000) / 10000
	d.TotalCents = d.SubtotalCents + d.TaxCents
	return d
}

func (d invoiceData) check() error {
	var sum int64
	for _, l := range d.Lines {
		if l.LineCents != l.Quantity*l.UnitCents {
			return fmt.Errorf("line total mismatch in generated invoice %s", d.InvoiceNumber)
		}
		sum += l.LineCents
	}
	if sum != d.SubtotalCents || d.SubtotalCents+d.TaxCents != d.TotalCents {
		return fmt.Errorf("generated invoice %s totals do not add up", d.InvoiceNumber)
	}
	return nil
}

type invoiceExpectedLine struct {
	Description string `json:"description"`
	Quantity    string `json:"quantity"`
	UnitPrice   string `json:"unit_price"`
	LineTotal   string `json:"line_total"`
}

type invoiceExpected struct {
	InvoiceNumber string                `json:"invoice_number"`
	IssueDate     string                `json:"issue_date"`
	Currency      string                `json:"currency"`
	SellerName    string                `json:"seller_name"`
	BuyerName     string                `json:"buyer_name"`
	LineItems     []invoiceExpectedLine `json:"line_items"`
	Subtotal      string                `json:"subtotal"`
	Tax           string                `json:"tax"`
	Total         string                `json:"total"`
}

func (d invoiceData) expected() invoiceExpected {
	lines := make([]invoiceExpectedLine, 0, len(d.Lines))
	for _, l := range d.Lines {
		lines = append(lines, invoiceExpectedLine{
			Description: l.Description,
			Quantity:    strconv.FormatInt(l.Quantity, 10),
			UnitPrice:   formatCents(l.UnitCents, 0),
			LineTotal:   formatCents(l.LineCents, 0),
		})
	}
	return invoiceExpected{
		InvoiceNumber: d.InvoiceNumber,
		IssueDate:     d.IssueDate.Format("2006-01-02"),
		Currency:      d.Currency,
		SellerName:    d.SellerName,
		BuyerName:     d.BuyerName,
		LineItems:     lines,
		Subtotal:      formatCents(d.SubtotalCents, 0),
		Tax:           formatCents(d.TaxCents, 0),
		Total:         formatCents(d.TotalCents, 0),
	}
}

// formatCents renders integer cents as a decimal string; styles 1 and 2 add
// thousands separators for the invoice text only, never for the expected answer.
func formatCents(cents int64, style int) string {
	intStr := strconv.FormatInt(cents/100, 10)
	switch style {
	case 1:
		intStr = groupThousands(intStr, ',')
	case 2:
		intStr = groupThousands(intStr, '.')
	}
	sep := "."
	if style == 2 {
		sep = ","
	}
	return intStr + sep + fmt.Sprintf("%02d", cents%100)
}

func groupThousands(s string, sep rune) string {
	var out strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			out.WriteRune(sep)
		}
		out.WriteRune(r)
	}
	return out.String()
}

const invoiceInstruction = `Read the invoice below and return ONLY one JSON object with exactly these keys:
"invoice_number", "issue_date" (YYYY-MM-DD), "currency" (ISO 4217), "seller_name", "buyer_name",
"line_items" (an array of objects with "description", "quantity", "unit_price", "line_total"),
"subtotal", "tax", "total".
Write quantities and money as decimal strings without thousands separators, for example "1234.56".
No extra keys, no commentary.`

func renderInvoiceCase(d invoiceData, r *rand.Rand) string {
	labels := makeInvoiceLabels(d.German)
	date := formatDate(d.IssueDate, d.DateStyle, d.German)
	var b strings.Builder
	b.WriteString(invoiceInstruction)
	b.WriteString("\n\n---\n\n")
	switch d.Layout {
	case 0: // block
		fmt.Fprintf(&b, "%s\n%s: %s\n%s: %s\n%s: %s\n%s: %s\n%s: %s\n\n",
			labels.title, labels.number, d.InvoiceNumber, labels.date, date,
			labels.seller, d.SellerName, labels.buyer, d.BuyerName, labels.po, d.PONumber)
		for _, l := range d.Lines {
			fmt.Fprintf(&b, "%s | %s | %s x %s | %s\n",
				l.Description, labels.qty, strconv.FormatInt(l.Quantity, 10),
				formatCents(l.UnitCents, d.NumberStyle), formatCents(l.LineCents, d.NumberStyle))
		}
		fmt.Fprintf(&b, "\n%s: %s %s\n%s: %s %s\n%s: %s %s\n",
			labels.subtotal, d.Currency, formatCents(d.SubtotalCents, d.NumberStyle),
			labels.tax, d.Currency, formatCents(d.TaxCents, d.NumberStyle),
			labels.total, d.Currency, formatCents(d.TotalCents, d.NumberStyle))
	case 1: // table
		fmt.Fprintf(&b, "%s  %s  %s\n%s: %s   %s: %s   %s: %s\n\n",
			labels.title, d.InvoiceNumber, date,
			labels.seller, d.SellerName, labels.buyer, d.BuyerName, labels.po, d.PONumber)
		fmt.Fprintf(&b, "%-36s %5s %14s %14s\n", labels.description, labels.qty, labels.unit, labels.line)
		for _, l := range d.Lines {
			fmt.Fprintf(&b, "%-36s %5s %14s %14s\n", l.Description, strconv.FormatInt(l.Quantity, 10),
				formatCents(l.UnitCents, d.NumberStyle), formatCents(l.LineCents, d.NumberStyle))
		}
		fmt.Fprintf(&b, "\n%36s %s\n%36s %s\n%36s %s\n",
			labels.subtotal, formatCents(d.SubtotalCents, d.NumberStyle),
			labels.tax, formatCents(d.TaxCents, d.NumberStyle),
			labels.total, formatCents(d.TotalCents, d.NumberStyle))
		fmt.Fprintf(&b, "%s: %s\n", labels.currency, d.Currency)
	case 2: // letter
		fmt.Fprintf(&b, "%s\n%s\n%s\n\n%s: %s\n%s: %s\n%s: %s\n%s: %s\n\n",
			d.SellerName, labels.title, d.InvoiceNumber,
			labels.date, date, labels.buyer, d.BuyerName, labels.po, d.PONumber, labels.currency, d.Currency)
		for _, l := range d.Lines {
			fmt.Fprintf(&b, "%s\n  %s: %s\n  %s: %s\n  %s: %s\n",
				l.Description, labels.qty, strconv.FormatInt(l.Quantity, 10),
				labels.unit, formatCents(l.UnitCents, d.NumberStyle),
				labels.line, formatCents(l.LineCents, d.NumberStyle))
		}
		fmt.Fprintf(&b, "\n%s %s\n%s %s\n%s %s\n",
			labels.subtotal, formatCents(d.SubtotalCents, d.NumberStyle),
			labels.tax, formatCents(d.TaxCents, d.NumberStyle),
			labels.total, formatCents(d.TotalCents, d.NumberStyle))
	default: // compact
		fmt.Fprintf(&b, "%s %s | %s | %s | %s | %s | %s\n",
			labels.title, d.InvoiceNumber, date, d.SellerName, d.BuyerName, d.PONumber, d.Currency)
		for _, l := range d.Lines {
			fmt.Fprintf(&b, "%s;%s;%s;%s;%s\n", l.Description, strconv.FormatInt(l.Quantity, 10),
				formatCents(l.UnitCents, d.NumberStyle), formatCents(l.LineCents, d.NumberStyle), labels.qty)
		}
		fmt.Fprintf(&b, "%s=%s;%s=%s;%s=%s\n",
			labels.subtotal, formatCents(d.SubtotalCents, d.NumberStyle),
			labels.tax, formatCents(d.TaxCents, d.NumberStyle),
			labels.total, formatCents(d.TotalCents, d.NumberStyle))
	}
	fmt.Fprintf(&b, "\n%s\n", d.Note)
	// A second, unused document number to ensure the stated invoice number is
	// the one the model reports.
	if r.Intn(2) == 0 {
		fmt.Fprintf(&b, "%s: %s\n", labels.reference, fmt.Sprintf("REF-%04d", 1000+r.Intn(9000)))
	}
	return b.String()
}

type invoiceLabels struct {
	title, number, date, seller, buyer, po, description, qty, unit, line, subtotal, tax, total, currency, reference string
}

func makeInvoiceLabels(german bool) invoiceLabels {
	if german {
		return invoiceLabels{"RECHNUNG", "Rechnungsnummer", "Ausstellungsdatum", "Verkäufer", "Käufer",
			"Bestellnummer", "Beschreibung", "Menge", "Einzelpreis", "Gesamt", "Zwischensumme",
			"MwSt", "Gesamtbetrag", "Währung", "Referenz"}
	}
	return invoiceLabels{"INVOICE", "Invoice No.", "Issue Date", "Seller", "Buyer",
		"Purchase Order", "Description", "Qty", "Unit Price", "Line Total", "Subtotal",
		"Tax", "Total", "Currency", "Reference"}
}

// formatDate avoids ambiguous numeric month/day order completely: a dotted or
// slash style is only ever used with day 13..28, where day cannot be a month.
func formatDate(t time.Time, style int, german bool) string {
	switch style {
	case 0:
		return t.Format("2006-01-02")
	case 1:
		return fmt.Sprintf("%02d %s %d", t.Day(), t.Month().String(), t.Year())
	case 2:
		return fmt.Sprintf("%s %02d, %d", t.Month().String(), t.Day(), t.Year())
	case 3:
		months := []string{"Januar", "Februar", "März", "April", "Mai", "Juni", "Juli", "August", "September", "Oktober", "November", "Dezember"}
		return fmt.Sprintf("%02d. %s %d", t.Day(), months[t.Month()-1], t.Year())
	default:
		if german {
			return t.Format("02.01.2006")
		}
		return t.Format("02/01/2006")
	}
}
