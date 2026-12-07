package event

import (
	"bytes"
	"context"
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

// TicketEmail is the data rendered into a paid ticket order email.
type TicketEmail struct {
	To            string
	EventTitle    string
	InvoiceNumber string
	TicketName    string
	Quantity      int
	UnitPrice     int64
	Total         int64
	Currency      string
	PaymentMethod string
	PaymentType   string
	VANumber      string
	EventStartsAt time.Time
	VenueName     string
	VenueAddress  string
}

// TicketMailer delivers e-ticket email to buyers. Enabled reports whether
// delivery is configured; when false nothing is sent and the order flow keeps
// working.
type TicketMailer interface {
	Enabled() bool
	SendTicket(ctx context.Context, ticket TicketEmail) error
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

type logTicketMailer struct {
	logger *slog.Logger
}

func (m *logTicketMailer) Enabled() bool { return true }

func (m *logTicketMailer) SendTicket(_ context.Context, ticket TicketEmail) error {
	m.logger.Info("ticket email delivery is in log mode",
		"to", ticket.To,
		"subject", ticketEmailSubject(ticket),
		"body", ticketEmailText(ticket),
	)
	return nil
}

type resendTicketMailer struct {
	apiKey string
	from   string
	client *http.Client
}

func (m *resendTicketMailer) Enabled() bool { return true }

type resendTicketPayload struct {
	From    string   `json:"from"`
	To      []string `json:"to"`
	Subject string   `json:"subject"`
	HTML    string   `json:"html"`
	Text    string   `json:"text"`
}

func (m *resendTicketMailer) SendTicket(ctx context.Context, ticket TicketEmail) error {
	payload, err := json.Marshal(resendTicketPayload{
		From:    m.from,
		To:      []string{ticket.To},
		Subject: ticketEmailSubject(ticket),
		HTML:    ticketEmailHTML(ticket),
		Text:    ticketEmailText(ticket),
	})
	if err != nil {
		return fmt.Errorf("encode ticket email payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.resend.com/emails", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build ticket email request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+m.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := m.client.Do(req)
	if err != nil {
		return fmt.Errorf("send ticket email: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return fmt.Errorf("send ticket email: provider returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func ticketEmailSubject(ticket TicketEmail) string {
	return fmt.Sprintf("E-tiket Fayrly: %s (%s)", ticket.EventTitle, ticket.InvoiceNumber)
}

func paymentSummary(ticket TicketEmail) string {
	// Core API charges store a friendly method (bca_va, qris, ...), while Snap
	// checkouts only carry the Midtrans payment type, so fall back to it.
	label := strings.TrimSpace(ticket.PaymentMethod)
	if label == "" {
		label = strings.TrimSpace(ticket.PaymentType)
	}
	switch label {
	case "bca_va":
		label = "Virtual Account BCA"
	case "bni_va":
		label = "Virtual Account BNI"
	case "bri_va":
		label = "Virtual Account BRI"
	case "permata_va":
		label = "Virtual Account Permata"
	case "mandiri_va":
		label = "Mandiri Bill Payment"
	case "qris":
		label = "QRIS"
	case "gopay":
		label = "GoPay"
	case "bank_transfer":
		label = "Transfer Bank"
	case "echannel":
		label = "Mandiri Bill Payment"
	case "other_qris":
		label = "QRIS"
	}
	if label == "" {
		return "-"
	}
	if number := strings.TrimSpace(ticket.VANumber); number != "" {
		return label + " " + number
	}
	return label
}

func eventDateLabel(at time.Time) string {
	if at.IsZero() {
		return "-"
	}
	return at.In(time.FixedZone("WIB", 7*60*60)).Format("02 Jan 2006 15:04") + " WIB"
}

func formatRupiah(amount int64) string {
	digits := strconv.FormatInt(amount, 10)
	var out strings.Builder
	for i, r := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			out.WriteByte('.')
		}
		out.WriteRune(r)
	}
	return "Rp" + out.String()
}

func ticketEmailText(ticket TicketEmail) string {
	var b strings.Builder
	b.WriteString("Halo,\n\n")
	b.WriteString("Pembayaran tiket Anda sudah kami terima. Ini adalah e-tiket resmi Anda.\n\n")
	fmt.Fprintf(&b, "No. invoice : %s\n", ticket.InvoiceNumber)
	fmt.Fprintf(&b, "Acara       : %s\n", ticket.EventTitle)
	fmt.Fprintf(&b, "Jadwal      : %s\n", eventDateLabel(ticket.EventStartsAt))
	if strings.TrimSpace(ticket.VenueName) != "" {
		fmt.Fprintf(&b, "Lokasi      : %s\n", ticket.VenueName)
	}
	if strings.TrimSpace(ticket.VenueAddress) != "" {
		fmt.Fprintf(&b, "Alamat      : %s\n", ticket.VenueAddress)
	}
	b.WriteString("\nRincian tiket:\n")
	fmt.Fprintf(&b, "%s x %d @ %s\n", ticket.TicketName, ticket.Quantity, formatRupiah(ticket.UnitPrice))
	fmt.Fprintf(&b, "Total       : %s\n", formatRupiah(ticket.Total))
	fmt.Fprintf(&b, "Pembayaran  : %s\n", paymentSummary(ticket))
	b.WriteString("\nTunjukkan email ini (atau tangkapan layarnya) di pintu masuk acara.\n\n")
	b.WriteString("Salam,\nTim Fayrly\n")
	return b.String()
}

func ticketEmailHTML(ticket TicketEmail) string {
	venue := ""
	if strings.TrimSpace(ticket.VenueName) != "" {
		venue = `<p style="margin:0 0 8px;font-size:14px;line-height:1.6;color:#475569;">Lokasi: ` + html.EscapeString(ticket.VenueName) + `</p>`
	}
	if strings.TrimSpace(ticket.VenueAddress) != "" {
		venue += `<p style="margin:0;font-size:14px;line-height:1.6;color:#475569;">` + html.EscapeString(ticket.VenueAddress) + `</p>`
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="id">
  <body style="margin:0;padding:24px;background:#f6f9f7;font-family:Arial,Helvetica,sans-serif;color:#0f172a;">
    <div style="max-width:520px;margin:0 auto;background:#ffffff;border:1px solid #e2e8f0;border-radius:16px;padding:32px;">
      <p style="margin:0 0 4px;font-size:13px;letter-spacing:2px;text-transform:uppercase;color:#059669;font-weight:700;">Fayrly</p>
      <h1 style="margin:0 0 8px;font-size:22px;color:#0f172a;">E-tiket Anda sudah terbit</h1>
      <p style="margin:0 0 20px;font-size:15px;line-height:1.6;color:#334155;">
        Pembayaran tiket Anda sudah kami terima. Tunjukkan email ini (atau tangkapan layarnya) di pintu masuk acara.
      </p>
      <div style="margin:0 0 20px;padding:16px;border-radius:12px;background:#ecfdf5;">
        <p style="margin:0 0 6px;font-size:17px;font-weight:700;color:#047857;">%s</p>
        <p style="margin:0;font-size:13px;color:#065f46;">No. invoice %s</p>
      </div>
      <p style="margin:0 0 4px;font-size:14px;color:#475569;">Jadwal: <strong>%s</strong></p>
      %s
      <table style="width:100%%;margin:20px 0 0;border-collapse:collapse;font-size:14px;color:#334155;">
        <tr>
          <td style="padding:10px 0;border-top:1px solid #e2e8f0;">%s × %d</td>
          <td style="padding:10px 0;border-top:1px solid #e2e8f0;text-align:right;">%s / tiket</td>
        </tr>
        <tr>
          <td style="padding:10px 0;border-top:1px solid #e2e8f0;font-weight:700;">Total</td>
          <td style="padding:10px 0;border-top:1px solid #e2e8f0;text-align:right;font-weight:700;">%s</td>
        </tr>
        <tr>
          <td style="padding:10px 0;border-top:1px solid #e2e8f0;">Pembayaran</td>
          <td style="padding:10px 0;border-top:1px solid #e2e8f0;text-align:right;">%s</td>
        </tr>
      </table>
    </div>
    <p style="max-width:520px;margin:16px auto 0;font-size:12px;color:#94a3b8;text-align:center;">Email otomatis dari Fayrly. Jangan balas email ini.</p>
  </body>
</html>`,
		html.EscapeString(ticket.EventTitle),
		html.EscapeString(ticket.InvoiceNumber),
		html.EscapeString(eventDateLabel(ticket.EventStartsAt)),
		venue,
		html.EscapeString(ticket.TicketName), ticket.Quantity,
		html.EscapeString(formatRupiah(ticket.UnitPrice)),
		html.EscapeString(formatRupiah(ticket.Total)),
		html.EscapeString(paymentSummary(ticket)),
	)
}
