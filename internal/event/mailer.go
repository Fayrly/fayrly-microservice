package event

import (
	"bytes"
	"context"
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// brandLogoPNG is the rasterised wordmark inlined into the email header, so the
// logo shows up even in clients that block remote images or do not render SVG.
//
//go:embed assets/brand-logo.png
var brandLogoPNG []byte

// paymentIconAssets holds the brand marks shown on the invoice. Email clients do
// not render SVG, so the logos ship as PNG.
//
//go:embed assets/payments/*.png
var paymentIconAssets embed.FS

// ticketLogoContentID and paymentIconContentID are the CIDs the inline images
// point at.
const (
	ticketLogoContentID  = "brand-logo"
	paymentIconContentID = "pay-icon"
)

// companyName and companyAddress are the legal-entity details printed beside
// the logo in the email header and in the plain-text signature.
const (
	companyName    = "PT Fatamorgana Abadi Indah Harapan Angkasa"
	companyAddress = "Pacific Century Place SCBD, Tower A Lt. 12, Jl. Jend. Sudirman Kav. 52-53, Senayan, Kebayoran Baru, Jakarta Selatan 12190"
)

// TicketEmailItem is one attendee's ticket inside a ticket email.
type TicketEmailItem struct {
	AttendeeName string
	VerifyURL    string
	QRPNG        []byte
}

// TicketEmail is the data rendered into an e-ticket email. One message is sent
// per attendee email address and carries only the tickets that person holds.
type TicketEmail struct {
	To            string
	EventTitle    string
	InvoiceNumber string
	TicketName    string
	EventStartsAt time.Time
	VenueName     string
	VenueAddress  string
	Tickets       []TicketEmailItem
}

// InvoiceEmail is the paid order receipt. It carries the prices that the
// e-ticket email leaves out, and it goes once per order to the buyer address.
type InvoiceEmail struct {
	To            string
	InvoiceNumber string
	EventTitle    string
	EventStartsAt time.Time
	VenueName     string
	VenueAddress  string
	TicketName    string
	Quantity      int
	UnitPrice     int64
	TotalAmount   int64
	Currency      string
	PaymentType   string
	PaymentMethod string
	PaidAt        time.Time
}

// TicketMailer delivers e-ticket and invoice email to buyers. Enabled reports
// whether delivery is configured; when false nothing is sent and the order flow
// keeps working.
type TicketMailer interface {
	Enabled() bool
	SendTicket(ctx context.Context, ticket TicketEmail) error
	SendInvoice(ctx context.Context, invoice InvoiceEmail) error
}

type MailerConfig struct {
	Mode         string
	ResendAPIKey string
	From         string
	Logger       *slog.Logger
}

// NewMailer picks a delivery backend for ticket email. MAIL_MODE=log writes the
// message to the structured log (development only); otherwise a Resend API key
// enables real delivery. Anything else leaves delivery disabled.
func NewMailer(cfg MailerConfig) TicketMailer {
	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	switch mode {
	case "log":
		logger := cfg.Logger
		if logger == nil {
			logger = slog.Default()
		}
		return &logTicketMailer{logger: logger}
	case "off", "disabled":
		return disabledTicketMailer{}
	}
	if strings.TrimSpace(cfg.ResendAPIKey) != "" && strings.TrimSpace(cfg.From) != "" {
		return &resendTicketMailer{
			apiKey: cfg.ResendAPIKey,
			from:   cfg.From,
			client: &http.Client{Timeout: 10 * time.Second},
		}
	}
	return disabledTicketMailer{}
}

type disabledTicketMailer struct{}

func (disabledTicketMailer) Enabled() bool { return false }

func (disabledTicketMailer) SendTicket(context.Context, TicketEmail) error {
	return ErrTicketMailUnavailable
}

func (disabledTicketMailer) SendInvoice(context.Context, InvoiceEmail) error {
	return ErrTicketMailUnavailable
}

type logTicketMailer struct {
	logger *slog.Logger
}

func (m *logTicketMailer) Enabled() bool { return true }

func (m *logTicketMailer) SendTicket(_ context.Context, ticket TicketEmail) error {
	m.logger.Info("ticket email delivery is in log mode",
		"to", ticket.To,
		"subject", ticketEmailSubject(ticket),
		"tickets", len(ticket.Tickets),
		"body", ticketEmailText(ticket),
	)
	return nil
}

func (m *logTicketMailer) SendInvoice(_ context.Context, invoice InvoiceEmail) error {
	m.logger.Info("invoice email delivery is in log mode",
		"to", invoice.To,
		"subject", invoiceEmailSubject(invoice),
		"invoice", invoice.InvoiceNumber,
		"body", invoiceEmailText(invoice),
	)
	return nil
}

type resendTicketMailer struct {
	apiKey string
	from   string
	client *http.Client
}

func (m *resendTicketMailer) Enabled() bool { return true }

type resendAttachment struct {
	Content   string `json:"content"`
	Filename  string `json:"filename"`
	ContentID string `json:"content_id,omitempty"`
}

type resendTicketPayload struct {
	From        string             `json:"from"`
	To          []string           `json:"to"`
	Subject     string             `json:"subject"`
	HTML        string             `json:"html"`
	Text        string             `json:"text"`
	Attachments []resendAttachment `json:"attachments,omitempty"`
}

func (m *resendTicketMailer) SendTicket(ctx context.Context, ticket TicketEmail) error {
	return m.post(ctx, "ticket email", resendTicketPayload{
		From:        m.from,
		To:          []string{ticket.To},
		Subject:     ticketEmailSubject(ticket),
		HTML:        ticketEmailHTML(ticket),
		Text:        ticketEmailText(ticket),
		Attachments: resendAttachments(ticket),
	})
}

func (m *resendTicketMailer) SendInvoice(ctx context.Context, invoice InvoiceEmail) error {
	return m.post(ctx, "invoice email", resendTicketPayload{
		From:        m.from,
		To:          []string{invoice.To},
		Subject:     invoiceEmailSubject(invoice),
		HTML:        invoiceEmailHTML(invoice),
		Text:        invoiceEmailText(invoice),
		Attachments: invoiceAttachments(invoice),
	})
}

func (m *resendTicketMailer) post(ctx context.Context, kind string, payload resendTicketPayload) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode %s payload: %w", kind, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.resend.com/emails", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build %s request: %w", kind, err)
	}
	req.Header.Set("Authorization", "Bearer "+m.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := m.client.Do(req)
	if err != nil {
		return fmt.Errorf("send %s: %w", kind, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return fmt.Errorf("send %s: provider returned %d: %s", kind, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// resendLogoAttachments inlines the wordmark so the header renders in every
// client, even when remote images are blocked.
func resendLogoAttachments() []resendAttachment {
	if len(brandLogoPNG) == 0 {
		return nil
	}
	return []resendAttachment{{
		Content:   base64.StdEncoding.EncodeToString(brandLogoPNG),
		Filename:  "fayrly-logo.png",
		ContentID: ticketLogoContentID,
	}}
}

// paymentLogo is one brand mark on the invoice. Name is the bank or wallet name
// printed beside the mark, and Wordmark says the image already shows that name,
// so the invoice must not print it twice. Width and Height are the display size
// in pixels; the PNG is twice that size so it stays sharp on retina screens.
type paymentLogo struct {
	File     string
	Name     string
	Wordmark bool
	Width    int
	Height   int
}

// paymentLogos maps a payment channel to its real brand mark, so a BRI virtual
// account shows the BRI logo instead of a generic bank glyph.
var paymentLogos = map[string]paymentLogo{
	"bca":     {File: "bca", Name: "BCA", Wordmark: true, Width: 58, Height: 18},
	"bni":     {File: "bni", Name: "BNI", Wordmark: true, Width: 62, Height: 18},
	"bri":     {File: "bri", Name: "BRI", Width: 22, Height: 22},
	"mandiri": {File: "mandiri", Name: "Mandiri", Wordmark: true, Width: 62, Height: 18},
	"permata": {File: "permata", Name: "Permata", Wordmark: true, Width: 73, Height: 18},
	"qris":    {File: "qris", Name: "QRIS", Wordmark: true, Width: 48, Height: 18},
	"gopay":   {File: "gopay", Name: "GoPay", Wordmark: true, Width: 77, Height: 18},
	"card":    {File: "card", Width: 22, Height: 22},
}

// paymentLogoKey picks the brand mark for the method the buyer paid with. The
// checkout method names the bank, so it wins over the generic Midtrans type.
func paymentLogoKey(method, paymentType string) string {
	for _, value := range []string{method, paymentType} {
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "bca_va":
			return "bca"
		case "bni_va":
			return "bni"
		case "bri_va":
			return "bri"
		case "permata_va":
			return "permata"
		case "mandiri_va", "echannel":
			return "mandiri"
		case "qris":
			return "qris"
		case "gopay":
			return "gopay"
		case "credit_card":
			return "card"
		}
	}
	return ""
}

// invoicePaymentLogo returns the PNG and its display size for the method on the
// invoice. A method without a known brand mark gets no logo, so the invoice
// still renders as text only.
func invoicePaymentLogo(invoice InvoiceEmail) ([]byte, paymentLogo, bool) {
	logo, ok := paymentLogos[paymentLogoKey(invoice.PaymentMethod, invoice.PaymentType)]
	if !ok {
		return nil, paymentLogo{}, false
	}
	png, err := paymentIconAssets.ReadFile("assets/payments/" + logo.File + ".png")
	if err != nil {
		return nil, paymentLogo{}, false
	}
	return png, logo, true
}

// paymentKind returns the payment kind in words, for example "Transfer bank
// (Virtual Account)". The Midtrans type wins, the checkout method is the fallback.
func paymentKind(invoice InvoiceEmail) string {
	for _, value := range []string{invoice.PaymentType, invoice.PaymentMethod} {
		if kind := paymentTypeLabel(value); kind != "" {
			return kind
		}
	}
	return ""
}

// paymentMethodParts splits the method into the brand and the payment kind for
// the plain-text invoice, which has no logo. A name that repeats the kind, as with
// QRIS or GoPay, is written only once.
func paymentMethodParts(invoice InvoiceEmail) (brand, kind string) {
	if _, logo, ok := invoicePaymentLogo(invoice); ok {
		brand = logo.Name
	}
	kind = paymentKind(invoice)
	if strings.EqualFold(brand, kind) {
		kind = ""
	}
	return brand, kind
}

// invoiceAttachments inlines the logo plus the payment icon when the method is
// known. Nothing else is attached: the invoice is the email body.
func invoiceAttachments(invoice InvoiceEmail) []resendAttachment {
	attachments := resendLogoAttachments()
	if icon, _, ok := invoicePaymentLogo(invoice); ok {
		attachments = append(attachments, resendAttachment{
			Content:   base64.StdEncoding.EncodeToString(icon),
			Filename:  "metode-bayar.png",
			ContentID: paymentIconContentID,
		})
	}
	return attachments
}

// resendAttachments inlines each QR image so it renders inside the email body.
func resendAttachments(ticket TicketEmail) []resendAttachment {
	attachments := make([]resendAttachment, 0, len(ticket.Tickets)+1)
	attachments = append(attachments, resendLogoAttachments()...)
	for i, item := range ticket.Tickets {
		if len(item.QRPNG) == 0 {
			continue
		}
		attachments = append(attachments, resendAttachment{
			Content:   base64.StdEncoding.EncodeToString(item.QRPNG),
			Filename:  fmt.Sprintf("tiket-%d.png", i+1),
			ContentID: ticketQRContentID(i),
		})
	}
	return attachments
}

func ticketQRContentID(index int) string {
	return fmt.Sprintf("ticket-qr-%d", index+1)
}

func ticketEmailSubject(ticket TicketEmail) string {
	if len(ticket.Tickets) > 1 {
		return fmt.Sprintf("E-tiket Fayrly: %s (%d tiket, %s)", ticket.EventTitle, len(ticket.Tickets), ticket.InvoiceNumber)
	}
	return fmt.Sprintf("E-tiket Fayrly: %s (%s)", ticket.EventTitle, ticket.InvoiceNumber)
}

func eventDateLabel(at time.Time) string {
	if at.IsZero() {
		return "-"
	}
	return at.In(time.FixedZone("WIB", 7*60*60)).Format("02 Jan 2006 15:04") + " WIB"
}

var indonesianMonths = [...]string{
	"Januari", "Februari", "Maret", "April", "Mei", "Juni",
	"Juli", "Agustus", "September", "Oktober", "November", "Desember",
}

// eventDateLabelFriendly renders the schedule the way the email reads it:
// "11 Desember 2026, 10:45 WIB".
func eventDateLabelFriendly(at time.Time) string {
	if at.IsZero() {
		return "-"
	}
	wib := at.In(time.FixedZone("WIB", 7*60*60))
	return fmt.Sprintf("%d %s %d, %s WIB", wib.Day(), indonesianMonths[int(wib.Month())-1], wib.Year(), wib.Format("15:04"))
}

// ticketEmailGreetingName greets the person who holds the tickets in this
// message, so a shared inbox owner still sees their own name.
func ticketEmailGreetingName(ticket TicketEmail) string {
	for _, item := range ticket.Tickets {
		if fields := strings.Fields(item.AttendeeName); len(fields) > 0 {
			return fields[0]
		}
	}
	return ""
}

// ticketHolderInitials builds the two-letter avatar label next to a holder name.
func ticketHolderInitials(name string) string {
	fields := strings.Fields(name)
	switch {
	case len(fields) == 0:
		return "?"
	case len(fields) == 1:
		runes := []rune(fields[0])
		if len(runes) > 1 {
			return strings.ToUpper(string(runes[:2]))
		}
		return strings.ToUpper(string(runes))
	default:
		first, second := []rune(fields[0]), []rune(fields[1])
		if len(first) == 0 || len(second) == 0 {
			return "?"
		}
		return strings.ToUpper(string(first[0]) + string(second[0]))
	}
}

func ticketEmailText(ticket TicketEmail) string {
	var b strings.Builder
	if greeting := ticketEmailGreetingName(ticket); greeting != "" {
		fmt.Fprintf(&b, "Halo %s,\n\n", greeting)
	} else {
		b.WriteString("Halo,\n\n")
	}
	fmt.Fprintf(&b, "Pembayaran tiket untuk event %q sudah kami terima. Ini e-tiket resmi kamu — simpan email ini biar gampang dibuka lagi pas di pintu masuk.\n\n", ticket.EventTitle)
	fmt.Fprintf(&b, "No. invoice : %s\n", ticket.InvoiceNumber)
	fmt.Fprintf(&b, "Acara       : %s\n", ticket.EventTitle)
	fmt.Fprintf(&b, "Jadwal      : %s\n", eventDateLabel(ticket.EventStartsAt))
	if strings.TrimSpace(ticket.VenueName) != "" {
		fmt.Fprintf(&b, "Lokasi      : %s\n", ticket.VenueName)
	}
	if strings.TrimSpace(ticket.VenueAddress) != "" {
		fmt.Fprintf(&b, "Alamat      : %s\n", ticket.VenueAddress)
	}
	fmt.Fprintf(&b, "\nTiket kamu (%d × %s):\n", len(ticket.Tickets), ticket.TicketName)
	for i, item := range ticket.Tickets {
		fmt.Fprintf(&b, "%d. %s — %s\n", i+1, ticket.TicketName, item.AttendeeName)
		fmt.Fprintf(&b, "   QR tiket: %s\n", item.VerifyURL)
	}
	b.WriteString("\nSatu QR cuma berlaku buat satu orang dan nggak bisa dipindah tangan.\n")
	b.WriteString("Tunjukkan QR ini (dari email atau tangkapan layar) ke panitia di pintu masuk.\n\n")
	b.WriteString("Salam hangat,\nTim Fayrly\n")
	fmt.Fprintf(&b, "\n%s\n%s\n", companyName, companyAddress)
	return b.String()
}

// emailHeader renders the wordmark plus the legal-entity block that opens every
// Fayrly email.
func emailHeader() string {
	return fmt.Sprintf(`<tr>
              <td style="padding:0 6px 18px;">
                <table role="presentation" cellpadding="0" cellspacing="0" style="width:100%%;">
                  <tr>
                    <td style="width:104px;padding:0 12px 0 0;vertical-align:middle;">
                      <img src="cid:brand-logo" alt="Fayrly" width="104" height="38" style="display:block;width:104px;height:auto;border:0;outline:none;text-decoration:none;" />
                    </td>
                    <td style="padding:0 0 0 12px;vertical-align:middle;border-left:1px solid #d9e2dd;">
                      <p style="margin:0;font-size:10.5px;line-height:1.45;font-weight:700;color:#334155;">%s</p>
                      <p style="margin:3px 0 0;font-size:10px;line-height:1.55;color:#8a9a94;">%s</p>
                    </td>
                  </tr>
                </table>
              </td>
            </tr>`,
		html.EscapeString(companyName), html.EscapeString(companyAddress))
}

// groupThousands writes 150000 as "150.000", the way Indonesian receipts do.
func groupThousands(amount int64) string {
	digits := strconv.FormatInt(amount, 10)
	var b strings.Builder
	for i, digit := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(digit)
	}
	return b.String()
}

// moneyLabel renders an amount with its currency: "Rp150.000".
func moneyLabel(amount int64, currency string) string {
	if currency == "" || strings.EqualFold(currency, "IDR") {
		return "Rp" + groupThousands(amount)
	}
	return groupThousands(amount) + " " + strings.ToUpper(currency)
}

// paymentTypeLabel turns a Midtrans payment type or Fayrly payment method into
// words a buyer recognises on a receipt.
func paymentTypeLabel(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "":
		return ""
	case "bank_transfer", "bca_va", "bni_va", "bri_va", "permata_va":
		return "Transfer bank (Virtual Account)"
	case "echannel", "mandiri_va":
		return "Mandiri Bill Payment"
	case "qris":
		return "QRIS"
	case "gopay":
		return "GoPay"
	case "credit_card":
		return "Kartu kredit"
	default:
		return strings.ToUpper(strings.TrimSpace(value))
	}
}

func invoiceEmailSubject(invoice InvoiceEmail) string {
	return fmt.Sprintf("Invoice Fayrly: %s (%s)", invoice.EventTitle, invoice.InvoiceNumber)
}

func invoiceEmailText(invoice InvoiceEmail) string {
	var b strings.Builder
	fmt.Fprintf(&b, "INVOICE %s — LUNAS\n\n", invoice.InvoiceNumber)
	if to := strings.TrimSpace(invoice.To); to != "" {
		fmt.Fprintf(&b, "Ditagihkan kepada : %s\n", to)
	}
	if brand, descriptor := paymentMethodParts(invoice); brand != "" || descriptor != "" {
		method := descriptor
		switch {
		case brand != "" && descriptor != "":
			method = brand + " — " + descriptor
		case brand != "":
			method = brand
		}
		fmt.Fprintf(&b, "Metode bayar      : %s\n", method)
	}
	if !invoice.PaidAt.IsZero() {
		fmt.Fprintf(&b, "Dibayar pada      : %s\n", eventDateLabelFriendly(invoice.PaidAt))
	}
	if !invoice.EventStartsAt.IsZero() {
		fmt.Fprintf(&b, "Jadwal acara      : %s\n", eventDateLabelFriendly(invoice.EventStartsAt))
	}
	fmt.Fprintf(&b, "\nRINCIAN PESANAN\n")
	fmt.Fprintf(&b, "%s — %d × %s = %s\n", invoice.TicketName, invoice.Quantity,
		moneyLabel(invoice.UnitPrice, invoice.Currency), moneyLabel(invoice.TotalAmount, invoice.Currency))
	fmt.Fprintf(&b, "Total dibayar     : %s\n", moneyLabel(invoice.TotalAmount, invoice.Currency))
	if name := strings.TrimSpace(invoice.VenueName); name != "" {
		fmt.Fprintf(&b, "Lokasi            : %s\n", name)
	}
	if address := strings.TrimSpace(invoice.VenueAddress); address != "" {
		fmt.Fprintf(&b, "Alamat            : %s\n", address)
	}
	b.WriteString("\nE-tiket dan QR-nya sudah kami kirim ke email pemegang tiket. Simpan email ini sebagai bukti pembayaran.\n\n")
	b.WriteString("Ada yang kurang jelas soal tagihan ini? Hubungi penyelenggara acara lewat halaman event di fayrly.my.id, atau balas email ini.\n\n")
	b.WriteString("Salam hangat,\nTim Fayrly\n")
	fmt.Fprintf(&b, "\n%s\n%s\n", companyName, companyAddress)
	return b.String()
}

// emailDividerHTML is the thin rule that splits the sections of an email.
const emailDividerHTML = `<div style="height:1px;background:#e8ecea;margin:22px 0 18px;line-height:1px;">&nbsp;</div>`

// emailShell frames a message the way every Fayrly email looks: grey page,
// centred white card, logo header and a small footer. Callers pass only the body.
func emailShell(title, body, footer string) string {
	return fmt.Sprintf(`<!doctype html>
<html lang="id">
  <head>
    <meta charset="utf-8" />
    <meta name="viewport" content="width=device-width, initial-scale=1" />
    <title>%s</title>
  </head>
  <body style="margin:0;padding:0;background:#f1f3f2;">
    <table role="presentation" cellpadding="0" cellspacing="0" style="width:100%%;background:#f1f3f2;">
      <tr>
        <td align="center" style="padding:26px 14px 34px;">
          <table role="presentation" cellpadding="0" cellspacing="0" style="width:100%%;max-width:560px;">
            %s
            <tr>
              <td style="background:#ffffff;border-radius:18px;padding:30px 26px 28px;font-family:Arial,Helvetica,sans-serif;color:#0f172a;">
                %s
              </td>
            </tr>
            <tr>
              <td style="padding:16px 8px 0;font-family:Arial,Helvetica,sans-serif;font-size:12px;line-height:1.7;color:#8a9a94;text-align:center;">
                %s
              </td>
            </tr>
          </table>
        </td>
      </tr>
    </table>
  </body>
</html>`, html.EscapeString(title), emailHeader(), body, footer)
}

// eventPlaceHTML renders the schedule line and the venue block the same way in
// the e-ticket and in the invoice.
func eventPlaceHTML(startsAt time.Time, venueName, venueAddress string) string {
	block := `<p style="margin:0 0 10px;font-size:15px;line-height:1.6;color:#334155;">📅 ` + eventDateLabelFriendly(startsAt) + `</p>`
	name, address := strings.TrimSpace(venueName), strings.TrimSpace(venueAddress)
	if name == "" && address == "" {
		return block
	}
	place := ""
	if name != "" {
		place = `<p style="margin:0 0 2px;font-size:15px;line-height:1.6;color:#334155;">` + html.EscapeString(name) + `</p>`
	}
	if address != "" {
		place += `<p style="margin:0;font-size:14px;line-height:1.7;color:#64748b;">` + html.EscapeString(address) + `</p>`
	}
	return block + `<table role="presentation" cellpadding="0" cellspacing="0" style="width:100%;margin:0;"><tr>` +
		`<td style="width:26px;vertical-align:top;font-size:15px;line-height:1.6;">📍</td>` +
		`<td style="vertical-align:top;">` + place + `</td></tr></table>`
}

// emailMetaLabelStyle is the small uppercase caption above a value column.
const emailMetaLabelStyle = "margin:0 0 5px;font-size:11px;letter-spacing:1.4px;text-transform:uppercase;color:#64748b;font-weight:700;"

// invoiceEmailHTML renders a billing document: invoice number and status on top,
// who is billed, a priced line item and the total. It deliberately does not look
// like the e-ticket that goes to the attendees.
func invoiceEmailHTML(invoice InvoiceEmail) string {
	issued := ""
	if !invoice.PaidAt.IsZero() {
		issued = `<p style="margin:7px 0 0;font-size:13px;color:#64748b;">` + html.EscapeString(eventDateLabelFriendly(invoice.PaidAt)) + `</p>`
	}
	head := `<table role="presentation" cellpadding="0" cellspacing="0" style="width:100%;"><tr>` +
		`<td style="vertical-align:top;">` +
		`<p style="` + emailMetaLabelStyle + `">Invoice</p>` +
		`<p style="margin:0;font-size:24px;line-height:1.25;font-weight:700;color:#0f172a;">` + html.EscapeString(invoice.InvoiceNumber) + `</p>` +
		`</td>` +
		`<td style="vertical-align:top;text-align:right;">` +
		`<span style="display:inline-block;padding:4px 12px;border-radius:999px;background:#def5e5;color:#1a4a3d;font-size:12px;font-weight:700;">Lunas</span>` +
		issued +
		`</td></tr></table>`

	billedTo := strings.TrimSpace(invoice.To)
	if billedTo == "" {
		billedTo = "Pembeli"
	}
	parties := `<table role="presentation" cellpadding="0" cellspacing="0" style="width:100%;"><tr>` +
		`<td style="width:50%;vertical-align:top;padding:0 12px 0 0;">` +
		`<p style="` + emailMetaLabelStyle + `">Ditagihkan kepada</p>` +
		`<p style="margin:0;font-size:14px;line-height:1.6;font-weight:700;color:#0f172a;word-break:break-all;">` + html.EscapeString(billedTo) + `</p>` +
		`</td>`
	_, logo, hasLogo := invoicePaymentLogo(invoice)
	brand := ""
	if hasLogo && !logo.Wordmark {
		brand = logo.Name
	}
	descriptor := paymentKind(invoice)
	if hasLogo && strings.EqualFold(logo.Name, descriptor) {
		// The logo already names the method, so printing the kind repeats it.
		descriptor = ""
	}
	if brand != "" || descriptor != "" || hasLogo {
		var value strings.Builder
		if hasLogo {
			gutter := "0"
			if brand != "" {
				gutter = "8px"
			}
			value.WriteString(fmt.Sprintf(`<table role="presentation" cellpadding="0" cellspacing="0" style="border-collapse:collapse;"><tr><td style="vertical-align:middle;padding:0 %s 0 0;line-height:0;"><img src="cid:%s" alt="" width="%d" height="%d" style="display:block;width:%dpx;height:%dpx;border:0;outline:none;" /></td>`, gutter, paymentIconContentID, logo.Width, logo.Height, logo.Width, logo.Height))
			if brand != "" {
				value.WriteString(`<td style="vertical-align:middle;font-size:14px;line-height:1.5;font-weight:700;color:#0f172a;">` + html.EscapeString(brand) + `</td>`)
			}
			value.WriteString(`</tr></table>`)
		} else if brand != "" {
			value.WriteString(`<p style="margin:0;font-size:14px;line-height:1.6;font-weight:700;color:#0f172a;">` + html.EscapeString(brand) + `</p>`)
		}
		if descriptor != "" {
			style := "margin:4px 0 0;font-size:12px;line-height:1.5;color:#64748b;"
			if brand == "" {
				style = "margin:0;font-size:14px;line-height:1.6;font-weight:700;color:#0f172a;"
			}
			value.WriteString(`<p style="` + style + `">` + html.EscapeString(descriptor) + `</p>`)
		}
		parties += `<td style="vertical-align:top;padding:0 0 0 12px;">` +
			`<p style="` + emailMetaLabelStyle + `">Metode bayar</p>` + value.String() +
			`</td>`
	}
	parties += `</tr></table>`

	column := "padding:0 0 9px;border-bottom:1px solid #e8ecea;font-size:11px;letter-spacing:1.2px;text-transform:uppercase;color:#64748b;font-weight:700;"
	lineItem := `<table role="presentation" cellpadding="0" cellspacing="0" style="width:100%;border-collapse:collapse;"><tr>` +
		`<td style="` + column + `">Deskripsi</td>` +
		`<td style="` + column + `text-align:center;">Qty</td>` +
		`<td style="` + column + `text-align:right;">Harga</td>` +
		`<td style="` + column + `text-align:right;">Jumlah</td>` +
		`</tr><tr>` +
		`<td style="padding:12px 10px 0 0;vertical-align:top;">` +
		`<p style="margin:0;font-size:14px;line-height:1.5;font-weight:700;color:#0f172a;">` + html.EscapeString(invoice.TicketName) + `</p>` +
		`<p style="margin:3px 0 0;font-size:12px;line-height:1.6;color:#64748b;">` + html.EscapeString(invoice.EventTitle) + `</p>` +
		`</td>` +
		fmt.Sprintf(`<td style="padding:12px 0 0;vertical-align:top;text-align:center;font-size:14px;color:#334155;">%d</td>`, invoice.Quantity) +
		`<td style="padding:12px 0 0 10px;vertical-align:top;text-align:right;white-space:nowrap;font-size:14px;color:#334155;">` + moneyLabel(invoice.UnitPrice, invoice.Currency) + `</td>` +
		`<td style="padding:12px 0 0 10px;vertical-align:top;text-align:right;white-space:nowrap;font-size:14px;font-weight:700;color:#0f172a;">` + moneyLabel(invoice.TotalAmount, invoice.Currency) + `</td>` +
		`</tr></table>`

	eventInfo := ""
	if !invoice.EventStartsAt.IsZero() {
		eventInfo += `<p style="margin:0 0 4px;font-size:13px;line-height:1.7;color:#475569;"><strong style="color:#334155;">Jadwal</strong> &middot; ` + html.EscapeString(eventDateLabelFriendly(invoice.EventStartsAt)) + `</p>`
	}
	venue := strings.Join(nonEmpty(invoice.VenueName, invoice.VenueAddress), ", ")
	if venue != "" {
		eventInfo += `<p style="margin:0;font-size:13px;line-height:1.7;color:#475569;"><strong style="color:#334155;">Lokasi</strong> &middot; ` + html.EscapeString(venue) + `</p>`
	}
	if eventInfo != "" {
		eventInfo = emailDividerHTML + eventInfo
	}

	body := fmt.Sprintf(`%s
                %s
                %s
                <p style="margin:16px 0 18px;font-size:14px;line-height:1.7;color:#334155;">Pembayaran untuk &#8220;%s&#8221; sudah kami terima. Ini invoice resmi pesananmu &#8212; simpan email ini sebagai bukti pembayaran.</p>
                %s
                <p style="margin:0 0 12px;font-size:11px;letter-spacing:1.4px;text-transform:uppercase;color:#64748b;font-weight:700;">Rincian pesanan</p>
                %s
                <table role="presentation" cellpadding="0" cellspacing="0" style="width:100%%;margin:16px 0 0;background:#f1f5f3;border-radius:12px;"><tr>
                  <td style="padding:14px 16px;font-size:14px;font-weight:700;color:#334155;">Total dibayar</td>
                  <td style="padding:14px 16px;font-size:18px;font-weight:700;color:#1a4a3d;text-align:right;white-space:nowrap;">%s</td>
                </tr></table>
                %s
                <p style="margin:0 0 12px;font-size:13px;line-height:1.7;color:#475569;">E-tiket dan QR-nya sudah kami kirim ke email pemegang tiket.</p>
                <p style="margin:0;font-size:13px;line-height:1.7;color:#475569;">Ada yang kurang jelas soal tagihan ini? Hubungi penyelenggara acara lewat halaman event di fayrly.my.id, atau balas email ini.</p>`,
		head, emailDividerHTML, parties,
		html.EscapeString(invoice.EventTitle),
		emailDividerHTML, lineItem,
		moneyLabel(invoice.TotalAmount, invoice.Currency),
		eventInfo,
	)

	return emailShell("Invoice "+invoice.InvoiceNumber, body,
		"Email otomatis dari Fayrly, nggak perlu dibalas. Invoice ini dibuat otomatis setelah pembayaran dikonfirmasi.")
}

// nonEmpty drops blank values so joined address parts skip missing venues.
func nonEmpty(values ...string) []string {
	kept := make([]string, 0, len(values))
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			kept = append(kept, trimmed)
		}
	}
	return kept
}

func ticketEmailHTML(ticket TicketEmail) string {
	greetingLine := "Hai,"
	if greeting := ticketEmailGreetingName(ticket); greeting != "" {
		greetingLine = "Hai " + html.EscapeString(greeting) + ","
	}

	var holders strings.Builder
	for _, item := range ticket.Tickets {
		name := html.EscapeString(strings.TrimSpace(item.AttendeeName))
		if name == "" {
			name = "Pemegang tiket"
		}
		fmt.Fprintf(&holders, `<table role="presentation" cellpadding="0" cellspacing="0" style="width:100%%;margin:0 0 14px;"><tr>`+
			`<td style="width:46px;vertical-align:top;"><span style="display:inline-block;width:38px;height:38px;line-height:38px;border-radius:999px;background:#def5e5;color:#1a4a3d;font-size:13px;font-weight:700;text-align:center;">%s</span></td>`+
			`<td style="vertical-align:top;padding-top:2px;"><p style="margin:0;font-size:15px;font-weight:700;color:#0f172a;">%s</p><p style="margin:2px 0 0;font-size:13px;color:#64748b;">%s</p></td>`+
			`<td style="vertical-align:top;padding-top:2px;text-align:right;white-space:nowrap;"><p style="margin:0;font-size:12px;color:#64748b;">Tiket kamu</p><p style="margin:2px 0 0;font-size:14px;font-weight:700;color:#0f172a;">1 &times; %s</p></td>`+
			`</tr></table>`,
			ticketHolderInitials(item.AttendeeName), name,
			html.EscapeString(ticket.TicketName), html.EscapeString(ticket.TicketName))
	}

	var cards strings.Builder
	for i, item := range ticket.Tickets {
		name := html.EscapeString(strings.TrimSpace(item.AttendeeName))
		if name == "" {
			name = "Pemegang tiket"
		}
		cards.WriteString(`<div style="margin:0 0 16px;padding:18px 18px 20px;border:1px solid #e8ecea;border-radius:14px;">`)
		if total := len(ticket.Tickets); total > 1 {
			fmt.Fprintf(&cards, `<p style="margin:0;font-size:11px;letter-spacing:1.4px;text-transform:uppercase;color:#64748b;font-weight:700;">Tiket %d dari %d</p>`, i+1, total)
		}
		fmt.Fprintf(&cards, `<p style="margin:6px 0 0;font-size:16px;font-weight:700;color:#0f172a;">%s</p>`, name)
		fmt.Fprintf(&cards, `<p style="margin:2px 0 0;font-size:13px;color:#64748b;">%s</p>`, html.EscapeString(ticket.TicketName))
		if len(item.QRPNG) > 0 {
			fmt.Fprintf(&cards, `<img src="cid:%s" alt="QR e-tiket" width="180" height="180" style="display:block;margin:16px auto 0;border-radius:10px;background:#ffffff;" />`, ticketQRContentID(i))
		}
		cards.WriteString(`<p style="margin:14px 0 0;font-size:12px;line-height:1.6;color:#64748b;text-align:center;">Tunjukkan QR ini ke panitia di pintu masuk — dari email atau tangkapan layar sama-sama boleh.</p>`)
		cards.WriteString(fmt.Sprintf(`<table role="presentation" cellpadding="0" cellspacing="0" align="center" style="margin:16px auto 0;"><tr><td style="background:#1a4a3d;border-radius:999px;"><a href="%s" style="display:inline-block;padding:12px 26px;font-size:14px;font-weight:700;color:#ffffff;text-decoration:none;">Lihat e-tiket</a></td></tr></table>`, html.EscapeString(item.VerifyURL)))
		cards.WriteString(`</div>`)
	}

	body := fmt.Sprintf(`<h1 style="margin:0 0 18px;font-size:22px;line-height:1.3;font-weight:700;color:#0f172a;">Yay, tiket event kamu berhasil dibeli!</h1>
                <p style="margin:0 0 12px;font-size:15px;color:#334155;">%s</p>
                <p style="margin:0 0 18px;font-size:15px;line-height:1.7;color:#334155;">Tiket untuk event &#8220;%s&#8221; sudah berhasil dibeli. Simpan email ini biar QR-nya gampang kamu buka lagi pas di pintu masuk.</p>
                <p style="margin:0 0 18px;font-size:14px;color:#64748b;">No. invoice : <strong style="color:#0f172a;">%s</strong></p>
                <div style="height:1px;background:#e8ecea;line-height:1px;">&nbsp;</div>
                <div style="padding:18px 0 4px;">%s</div>
                <div style="height:1px;background:#e8ecea;line-height:1px;">&nbsp;</div>
                <h2 style="margin:22px 0 12px;font-size:20px;line-height:1.35;font-weight:700;color:#0f172a;">%s</h2>
                %s
                %s
                <p style="margin:0 0 14px;font-size:11px;letter-spacing:1.4px;text-transform:uppercase;color:#64748b;font-weight:700;">QR tiket kamu</p>
                %s
                <p style="margin:0;font-size:13px;line-height:1.7;color:#475569;">Satu QR cuma berlaku buat satu orang dan nggak bisa dipindah tangan. Kalau tiketnya buat teman, teruskan email ini ke dia, ya.</p>`,
		greetingLine,
		html.EscapeString(ticket.EventTitle),
		html.EscapeString(ticket.InvoiceNumber),
		holders.String(),
		html.EscapeString(ticket.EventTitle),
		eventPlaceHTML(ticket.EventStartsAt, ticket.VenueName, ticket.VenueAddress),
		emailDividerHTML,
		cards.String(),
	)

	return emailShell("E-tiket "+ticket.EventTitle, body,
		"Email otomatis dari Fayrly, nggak perlu dibalas. Ada kendala? Hubungi penyelenggara acara lewat halaman event di fayrly.my.id.")
}
