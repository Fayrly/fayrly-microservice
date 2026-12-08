package event

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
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
		"tickets", len(ticket.Tickets),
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
	payload, err := json.Marshal(resendTicketPayload{
		From:        m.from,
		To:          []string{ticket.To},
		Subject:     ticketEmailSubject(ticket),
		HTML:        ticketEmailHTML(ticket),
		Text:        ticketEmailText(ticket),
		Attachments: resendAttachments(ticket),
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

// resendAttachments inlines each QR image so it renders inside the email body.
func resendAttachments(ticket TicketEmail) []resendAttachment {
	attachments := make([]resendAttachment, 0, len(ticket.Tickets))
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

func ticketEmailText(ticket TicketEmail) string {
	var b strings.Builder
	b.WriteString("Halo,\n\n")
	b.WriteString("Pembayaran tiket Anda sudah kami terima. Ini e-tiket resmi Anda.\n\n")
	fmt.Fprintf(&b, "No. invoice : %s\n", ticket.InvoiceNumber)
	fmt.Fprintf(&b, "Acara       : %s\n", ticket.EventTitle)
	fmt.Fprintf(&b, "Jadwal      : %s\n", eventDateLabel(ticket.EventStartsAt))
	if strings.TrimSpace(ticket.VenueName) != "" {
		fmt.Fprintf(&b, "Lokasi      : %s\n", ticket.VenueName)
	}
	if strings.TrimSpace(ticket.VenueAddress) != "" {
		fmt.Fprintf(&b, "Alamat      : %s\n", ticket.VenueAddress)
	}
	b.WriteString("\nTiket Anda:\n")
	for i, item := range ticket.Tickets {
		fmt.Fprintf(&b, "%d. %s — %s\n", i+1, ticket.TicketName, item.AttendeeName)
		fmt.Fprintf(&b, "   QR tiket: %s\n", item.VerifyURL)
	}
	b.WriteString("\nSatu QR hanya berlaku untuk satu orang dan tidak bisa dipindah tangan.\n")
	b.WriteString("Tunjukkan QR ini (dari email atau tangkapan layar) di pintu masuk acara.\n\n")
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

	var cards strings.Builder
	for i, item := range ticket.Tickets {
		cards.WriteString(`<div style="margin:16px 0 0;padding:16px;border:1px solid #e2e8f0;border-radius:12px;">`)
		cards.WriteString(`<p style="margin:0 0 2px;font-size:12px;letter-spacing:1px;text-transform:uppercase;color:#64748b;">` + html.EscapeString(ticket.TicketName) + `</p>`)
		cards.WriteString(`<p style="margin:0 0 12px;font-size:16px;font-weight:700;color:#0f172a;">` + html.EscapeString(item.AttendeeName) + `</p>`)
		if len(item.QRPNG) > 0 {
			cards.WriteString(fmt.Sprintf(`<img src="cid:%s" alt="QR e-tiket" width="180" height="180" style="display:block;border-radius:8px;background:#ffffff;" />`, ticketQRContentID(i)))
		}
		cards.WriteString(`<p style="margin:12px 0 0;font-size:12px;line-height:1.6;color:#64748b;">Tunjukkan QR ini ke panitia di pintu masuk. Satu QR hanya untuk satu orang.</p>`)
		cards.WriteString(`</div>`)
	}

	return fmt.Sprintf(`<!doctype html>
<html lang="id">
  <body style="margin:0;padding:24px;background:#f6f9f7;font-family:Arial,Helvetica,sans-serif;color:#0f172a;">
    <div style="max-width:520px;margin:0 auto;background:#ffffff;border:1px solid #e2e8f0;border-radius:16px;padding:32px;">
      <p style="margin:0 0 4px;font-size:13px;letter-spacing:2px;text-transform:uppercase;color:#059669;font-weight:700;">Fayrly</p>
      <h1 style="margin:0 0 8px;font-size:22px;color:#0f172a;">E-tiket Anda sudah terbit</h1>
      <p style="margin:0 0 20px;font-size:15px;line-height:1.6;color:#334155;">
        Pembayaran tiket Anda sudah kami terima. Berikut QR e-tiket milik Anda.
      </p>
      <div style="margin:0 0 20px;padding:16px;border-radius:12px;background:#ecfdf5;">
        <p style="margin:0 0 6px;font-size:17px;font-weight:700;color:#047857;">%s</p>
        <p style="margin:0;font-size:13px;color:#065f46;">No. invoice %s</p>
      </div>
      <p style="margin:0 0 4px;font-size:14px;color:#475569;">Jadwal: <strong>%s</strong></p>
      %s
      %s
    </div>
    <p style="max-width:520px;margin:16px auto 0;font-size:12px;color:#94a3b8;text-align:center;">Email otomatis dari Fayrly. Jangan balas email ini.</p>
  </body>
</html>`,
		html.EscapeString(ticket.EventTitle),
		html.EscapeString(ticket.InvoiceNumber),
		html.EscapeString(eventDateLabel(ticket.EventStartsAt)),
		venue,
		cards.String(),
	)
}
