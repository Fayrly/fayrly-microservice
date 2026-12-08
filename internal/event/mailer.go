package event

import (
	"bytes"
	"context"
	_ "embed"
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

// brandLogoPNG is the rasterised wordmark inlined into the email header, so the
// logo shows up even in clients that block remote images or do not render SVG.
//
//go:embed assets/brand-logo.png
var brandLogoPNG []byte

// ticketLogoContentID is the CID the header image points at.
const ticketLogoContentID = "brand-logo"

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
	attachments := make([]resendAttachment, 0, len(ticket.Tickets)+1)
	if len(brandLogoPNG) > 0 {
		attachments = append(attachments, resendAttachment{
			Content:   base64.StdEncoding.EncodeToString(brandLogoPNG),
			Filename:  "fayrly-logo.png",
			ContentID: ticketLogoContentID,
		})
	}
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

	venue := ""
	if name := strings.TrimSpace(ticket.VenueName); name != "" {
		venue = `<p style="margin:0 0 2px;font-size:15px;line-height:1.6;color:#334155;">` + html.EscapeString(name) + `</p>`
	}
	if address := strings.TrimSpace(ticket.VenueAddress); address != "" {
		venue += `<p style="margin:0;font-size:14px;line-height:1.7;color:#64748b;">` + html.EscapeString(address) + `</p>`
	}
	venueBlock := ""
	if venue != "" {
		venueBlock = `<table role="presentation" cellpadding="0" cellspacing="0" style="width:100%%;margin:0 0 4px;"><tr>` +
			`<td style="width:26px;vertical-align:top;font-size:15px;line-height:1.6;">📍</td>` +
			`<td style="vertical-align:top;">` + venue + `</td></tr></table>`
	}

	var cards strings.Builder
	for i, item := range ticket.Tickets {
		name := html.EscapeString(strings.TrimSpace(item.AttendeeName))
		if name == "" {
			name = "Pemegang tiket"
		}
		qr := ""
		if len(item.QRPNG) > 0 {
			qr = fmt.Sprintf(`<img src="cid:%s" alt="QR e-tiket" width="180" height="180" style="display:block;margin:16px auto 0;border-radius:10px;background:#ffffff;" />`, ticketQRContentID(i))
		}
		cards.WriteString(`<div style="margin:0 0 16px;padding:18px 18px 20px;border:1px solid #e8ecea;border-radius:14px;">`)
		if total := len(ticket.Tickets); total > 1 {
			cards.WriteString(fmt.Sprintf(`<p style="margin:0;font-size:11px;letter-spacing:1.4px;text-transform:uppercase;color:#64748b;font-weight:700;">Tiket %d dari %d</p>`, i+1, total))
		}
		cards.WriteString(`<p style="margin:6px 0 0;font-size:16px;font-weight:700;color:#0f172a;">` + name + `</p>`)
		cards.WriteString(`<p style="margin:2px 0 0;font-size:13px;color:#64748b;">` + html.EscapeString(ticket.TicketName) + `</p>`)
		cards.WriteString(qr)
		cards.WriteString(`<p style="margin:14px 0 0;font-size:12px;line-height:1.6;color:#64748b;text-align:center;">Tunjukkan QR ini ke panitia di pintu masuk — dari email atau tangkapan layar sama-sama boleh.</p>`)
		cards.WriteString(fmt.Sprintf(`<table role="presentation" cellpadding="0" cellspacing="0" align="center" style="margin:16px auto 0;"><tr><td style="background:#1a4a3d;border-radius:999px;"><a href="%s" style="display:inline-block;padding:12px 26px;font-size:14px;font-weight:700;color:#ffffff;text-decoration:none;">Lihat e-tiket</a></td></tr></table>`, html.EscapeString(item.VerifyURL)))
		cards.WriteString(`</div>`)
	}

	return fmt.Sprintf(`<!doctype html>
<html lang="id">
  <head>
    <meta charset="utf-8" />
    <meta name="viewport" content="width=device-width, initial-scale=1" />
    <title>E-tiket %s</title>
  </head>
  <body style="margin:0;padding:0;background:#f1f3f2;">
    <table role="presentation" cellpadding="0" cellspacing="0" style="width:100%%;background:#f1f3f2;">
      <tr>
        <td align="center" style="padding:26px 14px 34px;">
          <table role="presentation" cellpadding="0" cellspacing="0" style="width:100%%;max-width:560px;">
            <tr>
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
            </tr>
            <tr>
              <td style="background:#ffffff;border-radius:18px;padding:30px 26px 28px;font-family:Arial,Helvetica,sans-serif;color:#0f172a;">
                <h1 style="margin:0 0 18px;font-size:22px;line-height:1.3;font-weight:700;color:#0f172a;">Yay, tiket event kamu berhasil dibeli!</h1>
                <p style="margin:0 0 12px;font-size:15px;color:#334155;">%s</p>
                <p style="margin:0 0 18px;font-size:15px;line-height:1.7;color:#334155;">Tiket untuk event &#8220;%s&#8221; sudah berhasil dibeli. Simpan email ini biar QR-nya gampang kamu buka lagi pas di pintu masuk.</p>
                <p style="margin:0 0 18px;font-size:14px;color:#64748b;">No. invoice : <strong style="color:#0f172a;">%s</strong></p>
                <div style="height:1px;background:#e8ecea;line-height:1px;">&nbsp;</div>
                <div style="padding:18px 0 4px;">%s</div>
                <div style="height:1px;background:#e8ecea;line-height:1px;">&nbsp;</div>
                <h2 style="margin:22px 0 12px;font-size:20px;line-height:1.35;font-weight:700;color:#0f172a;">%s</h2>
                <p style="margin:0 0 10px;font-size:15px;line-height:1.6;color:#334155;">📅 %s</p>
                %s
                <div style="height:1px;background:#e8ecea;margin:22px 0 18px;line-height:1px;">&nbsp;</div>
                <p style="margin:0 0 14px;font-size:11px;letter-spacing:1.4px;text-transform:uppercase;color:#64748b;font-weight:700;">QR tiket kamu</p>
                %s
                <p style="margin:0;font-size:13px;line-height:1.7;color:#475569;">Satu QR cuma berlaku buat satu orang dan nggak bisa dipindah tangan. Kalau tiketnya buat teman, teruskan email ini ke dia, ya.</p>
              </td>
            </tr>
            <tr>
              <td style="padding:16px 8px 0;font-family:Arial,Helvetica,sans-serif;font-size:12px;line-height:1.7;color:#8a9a94;text-align:center;">
                Email otomatis dari Fayrly, nggak perlu dibalas. Ada kendala? Hubungi penyelenggara acara lewat halaman event di fayrly.my.id.
              </td>
            </tr>
          </table>
        </td>
      </tr>
    </table>
  </body>
</html>`,
		html.EscapeString(ticket.EventTitle),
		html.EscapeString(companyName),
		html.EscapeString(companyAddress),
		greetingLine,
		html.EscapeString(ticket.EventTitle),
		html.EscapeString(ticket.InvoiceNumber),
		holders.String(),
		html.EscapeString(ticket.EventTitle),
		eventDateLabelFriendly(ticket.EventStartsAt),
		venueBlock,
		cards.String(),
	)
}
