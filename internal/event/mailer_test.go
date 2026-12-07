package event

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func sampleTicket() TicketEmail {
	return TicketEmail{
		To:            "buyer@fayrly.test",
		EventTitle:    "Midtrans Sandbox Test Night",
		InvoiceNumber: "FAY-57c57ebd",
		TicketName:    "CAT 2",
		Quantity:      2,
		UnitPrice:     150000,
		Total:         300000,
		Currency:      "IDR",
		PaymentMethod: "bca_va",
		VANumber:      "19779998072785999313997",
		EventStartsAt: time.Date(2026, 12, 11, 3, 45, 0, 0, time.UTC),
		VenueName:     "Fayrly Test Arena",
		VenueAddress:  "Jl. Uji Pembayaran No. 1",
	}
}

func TestFormatRupiah(t *testing.T) {
	cases := map[int64]string{
		0:          "Rp0",
		500:        "Rp500",
		1000:       "Rp1.000",
		150000:     "Rp150.000",
		1234567:    "Rp1.234.567",
		1234567890: "Rp1.234.567.890",
	}
	for amount, want := range cases {
		if got := formatRupiah(amount); got != want {
			t.Errorf("formatRupiah(%d) = %q, want %q", amount, got, want)
		}
	}
}

func TestPaymentSummary(t *testing.T) {
	cases := []struct {
		name  string
		tiket TicketEmail
		want  string
	}{
		{"core api va with number", TicketEmail{PaymentMethod: "bca_va", VANumber: "12345"}, "Virtual Account BCA 12345"},
		{"snap falls back to payment type", TicketEmail{PaymentType: "qris"}, "QRIS"},
		{"other qris", TicketEmail{PaymentType: "other_qris"}, "QRIS"},
		{"gopay", TicketEmail{PaymentMethod: "gopay"}, "GoPay"},
		{"mandiri", TicketEmail{PaymentMethod: "mandiri_va"}, "Mandiri Bill Payment"},
		{"unknown label is kept", TicketEmail{PaymentMethod: "custom"}, "custom"},
		{"empty", TicketEmail{}, "-"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := paymentSummary(tc.tiket); got != tc.want {
				t.Fatalf("paymentSummary() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestEventDateLabelUsesWIB(t *testing.T) {
	at := time.Date(2026, 12, 11, 3, 45, 0, 0, time.UTC)
	if got, want := eventDateLabel(at), "11 Dec 2026 10:45 WIB"; got != want {
		t.Fatalf("eventDateLabel() = %q, want %q", got, want)
	}
	if got := eventDateLabel(time.Time{}); got != "-" {
		t.Fatalf("eventDateLabel(zero) = %q, want %q", got, "-")
	}
}

func TestTicketEmailSubject(t *testing.T) {
	want := "E-tiket Fayrly: Midtrans Sandbox Test Night (FAY-57c57ebd)"
	if got := ticketEmailSubject(sampleTicket()); got != want {
		t.Fatalf("ticketEmailSubject() = %q, want %q", got, want)
	}
}

func TestTicketEmailTextRendersOrderDetails(t *testing.T) {
	text := ticketEmailText(sampleTicket())
	for _, want := range []string{
		"No. invoice : FAY-57c57ebd",
		"Acara       : Midtrans Sandbox Test Night",
		"Jadwal      : 11 Dec 2026 10:45 WIB",
		"Lokasi      : Fayrly Test Arena",
		"Alamat      : Jl. Uji Pembayaran No. 1",
		"CAT 2 x 2 @ Rp150.000",
		"Total       : Rp300.000",
		"Pembayaran  : Virtual Account BCA 19779998072785999313997",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text email tidak memuat %q\n%s", want, text)
		}
	}
}

func TestTicketEmailTextOmitsEmptyVenue(t *testing.T) {
	ticket := sampleTicket()
	ticket.VenueName = ""
	ticket.VenueAddress = ""
	text := ticketEmailText(ticket)
	if strings.Contains(text, "Lokasi") || strings.Contains(text, "Alamat") {
		t.Fatalf("text email tidak boleh memuat lokasi kosong\n%s", text)
	}
}

func TestTicketEmailHTMLRendersAndEscapes(t *testing.T) {
	ticket := sampleTicket()
	ticket.EventTitle = `<script>alert("x")</script>`
	ticket.VenueName = "Arena <Bandung>"
	page := ticketEmailHTML(ticket)

	if strings.Contains(page, "<script>") {
		t.Fatalf("judul acara tidak di-escape:\n%s", page)
	}
	for _, want := range []string{
		"&lt;script&gt;alert(&#34;x&#34;)&lt;/script&gt;",
		"Arena &lt;Bandung&gt;",
		"No. invoice FAY-57c57ebd",
		"11 Dec 2026 10:45 WIB",
		"CAT 2 × 2",
		"Rp150.000 / tiket",
		"Rp300.000",
		"Virtual Account BCA 19779998072785999313997",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("html email tidak memuat %q", want)
		}
	}
}

func TestNewMailerModes(t *testing.T) {
	cases := []struct {
		name    string
		cfg     MailerConfig
		enabled bool
	}{
		{"log mode", MailerConfig{Mode: "log"}, true},
		{"disabled mode", MailerConfig{Mode: "off"}, false},
		{"auto without key", MailerConfig{Mode: "auto", From: "Fayrly <tickets@fayrly.my.id>"}, false},
		{"auto with key", MailerConfig{Mode: "auto", ResendAPIKey: "re_test", From: "Fayrly <tickets@fayrly.my.id>"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NewMailer(tc.cfg).Enabled(); got != tc.enabled {
				t.Fatalf("Enabled() = %v, want %v", got, tc.enabled)
			}
		})
	}
}

func TestLogMailerWritesMessage(t *testing.T) {
	var buf bytes.Buffer
	mailer := NewMailer(MailerConfig{Mode: "log", Logger: slog.New(slog.NewTextHandler(&buf, nil))})
	if err := mailer.SendTicket(context.Background(), sampleTicket()); err != nil {
		t.Fatalf("SendTicket() error = %v", err)
	}
	out := buf.String()
	for _, want := range []string{"ticket email delivery is in log mode", "buyer@fayrly.test", "FAY-57c57ebd"} {
		if !strings.Contains(out, want) {
			t.Errorf("log tidak memuat %q: %s", want, out)
		}
	}
}

func TestResendMailerPostsPayload(t *testing.T) {
	var got resendTicketPayload
	var auth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode payload: %v", err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	mailer := &resendTicketMailer{
		apiKey: "re_test_key",
		from:   "Fayrly <tickets@fayrly.my.id>",
		client: server.Client(),
	}
	// Point the mailer at the test server instead of api.resend.com.
	mailer.client.Transport = rewriteTransport{target: server.URL, base: http.DefaultTransport}

	if err := mailer.SendTicket(context.Background(), sampleTicket()); err != nil {
		t.Fatalf("SendTicket() error = %v", err)
	}
	if auth != "Bearer re_test_key" {
		t.Fatalf("Authorization = %q", auth)
	}
	if got.From != "Fayrly <tickets@fayrly.my.id>" || len(got.To) != 1 || got.To[0] != "buyer@fayrly.test" {
		t.Fatalf("payload pengirim/penerima salah: %+v", got)
	}
	if !strings.Contains(got.Subject, "FAY-57c57ebd") || got.HTML == "" || got.Text == "" {
		t.Fatalf("payload email tidak lengkap: %+v", got)
	}
}

// rewriteTransport sends every request to the test server while keeping the
// original URL available to the handler.
type rewriteTransport struct {
	target string
	base   http.RoundTripper
}

func (rt rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = "http"
	clone.URL.Host = strings.TrimPrefix(rt.target, "http://")
	return rt.base.RoundTrip(clone)
}
