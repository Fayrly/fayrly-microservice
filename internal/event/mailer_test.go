package event

import (
	"bytes"
	"context"
	"encoding/base64"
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
		To:            "budi@fayrly.test",
		EventTitle:    "Midtrans Sandbox Test Night",
		InvoiceNumber: "FAY-57c57ebd",
		TicketName:    "CAT 2",
		EventStartsAt: time.Date(2026, 12, 11, 3, 45, 0, 0, time.UTC),
		VenueName:     "Fayrly Test Arena",
		VenueAddress:  "Jl. Uji Pembayaran No. 1",
		Tickets: []TicketEmailItem{
			{
				AttendeeName: "Budi Santoso",
				VerifyURL:    "https://fayrly.my.id/t/aaa111",
				QRPNG:        []byte{0x89, 'P', 'N', 'G', 1},
			},
			{
				AttendeeName: "Sari Dewi",
				VerifyURL:    "https://fayrly.my.id/t/bbb222",
				QRPNG:        []byte{0x89, 'P', 'N', 'G', 2},
			},
		},
	}
}

func sampleInvoice() InvoiceEmail {
	return InvoiceEmail{
		To:            "budi@fayrly.test",
		InvoiceNumber: "FAY-57c57ebd",
		EventTitle:    "Midtrans Sandbox Test Night",
		EventStartsAt: time.Date(2026, 12, 11, 3, 45, 0, 0, time.UTC),
		VenueName:     "Fayrly Test Arena",
		VenueAddress:  "Jl. Uji Pembayaran No. 1",
		TicketName:    "CAT 2",
		Quantity:      2,
		UnitPrice:     150000,
		TotalAmount:   300000,
		Currency:      "IDR",
		PaymentType:   "bank_transfer",
		PaymentMethod: "bca_va",
		PaidAt:        time.Date(2026, 12, 9, 7, 5, 0, 0, time.UTC),
	}
}

func TestGroupThousands(t *testing.T) {
	cases := map[int64]string{0: "0", 500: "500", 150000: "150.000", 1250000: "1.250.000"}
	for amount, want := range cases {
		if got := groupThousands(amount); got != want {
			t.Errorf("groupThousands(%d) = %q, want %q", amount, got, want)
		}
	}
	if got, want := moneyLabel(300000, "IDR"), "Rp300.000"; got != want {
		t.Fatalf("moneyLabel() = %q, want %q", got, want)
	}
}

func TestInvoiceEmailSubject(t *testing.T) {
	want := "Invoice Fayrly: Midtrans Sandbox Test Night (FAY-57c57ebd)"
	if got := invoiceEmailSubject(sampleInvoice()); got != want {
		t.Fatalf("invoiceEmailSubject() = %q, want %q", got, want)
	}
}

func TestInvoiceEmailTextRendersAmounts(t *testing.T) {
	text := invoiceEmailText(sampleInvoice())
	for _, want := range []string{
		"INVOICE FAY-57c57ebd — LUNAS",
		"Ditagihkan kepada : budi@fayrly.test",
		"Jadwal acara      : 11 Desember 2026, 10:45 WIB",
		"CAT 2 — 2 × Rp150.000 = Rp300.000",
		"Total dibayar     : Rp300.000",
		"Metode bayar      : BCA — Transfer bank (Virtual Account)",
		"Dibayar pada      : 9 Desember 2026, 14:05 WIB",
		"PT Fatamorgana Abadi Indah Harapan Angkasa",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text invoice tidak memuat %q\n%s", want, text)
		}
	}
}

func TestInvoiceEmailTextOmitsUnknownPayment(t *testing.T) {
	invoice := sampleInvoice()
	invoice.PaymentType = ""
	invoice.PaymentMethod = ""
	invoice.PaidAt = time.Time{}
	text := invoiceEmailText(invoice)
	if strings.Contains(text, "Metode bayar") || strings.Contains(text, "Dibayar pada") {
		t.Fatalf("text invoice tidak boleh memuat metode/tanggal kosong\n%s", text)
	}
}

func TestInvoiceEmailHTMLRendersAmountsAndEscapes(t *testing.T) {
	invoice := sampleInvoice()
	invoice.EventTitle = `<script>alert("x")</script>`
	invoice.TicketName = "CAT <2>"
	page := invoiceEmailHTML(invoice)

	if strings.Contains(page, "<script>") {
		t.Fatalf("judul acara tidak di-escape:\n%s", page)
	}
	for _, want := range []string{
		"&lt;script&gt;alert(&#34;x&#34;)&lt;/script&gt;",
		"CAT &lt;2&gt;",
		"Ditagihkan kepada",
		"budi@fayrly.test",
		"FAY-57c57ebd",
		">Lunas<",
		">2</td>",
		"Rp150.000",
		"Rp300.000",
		"Total dibayar",
		"Transfer bank (Virtual Account)",
		"9 Desember 2026, 14:05 WIB",
		"11 Desember 2026, 10:45 WIB",
		`src="cid:brand-logo"`,
		"PT Fatamorgana Abadi Indah Harapan Angkasa",
		"Pacific Century Place SCBD, Tower A Lt. 12",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("html invoice tidak memuat %q", want)
		}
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
	if got, want := eventDateLabelFriendly(at), "11 Desember 2026, 10:45 WIB"; got != want {
		t.Fatalf("eventDateLabelFriendly() = %q, want %q", got, want)
	}
	if got := eventDateLabelFriendly(time.Time{}); got != "-" {
		t.Fatalf("eventDateLabelFriendly(zero) = %q, want %q", got, "-")
	}
}

func TestTicketEmailSubject(t *testing.T) {
	want := "E-tiket Fayrly: Midtrans Sandbox Test Night (2 tiket, FAY-57c57ebd)"
	if got := ticketEmailSubject(sampleTicket()); got != want {
		t.Fatalf("ticketEmailSubject() = %q, want %q", got, want)
	}
	single := sampleTicket()
	single.Tickets = single.Tickets[:1]
	if got, want := ticketEmailSubject(single), "E-tiket Fayrly: Midtrans Sandbox Test Night (FAY-57c57ebd)"; got != want {
		t.Fatalf("ticketEmailSubject(single) = %q, want %q", got, want)
	}
}

func TestTicketEmailTextRendersPerAttendeeQR(t *testing.T) {
	text := ticketEmailText(sampleTicket())
	for _, want := range []string{
		"No. invoice : FAY-57c57ebd",
		"Acara       : Midtrans Sandbox Test Night",
		"Jadwal      : 11 Dec 2026 10:45 WIB",
		"Lokasi      : Fayrly Test Arena",
		"Alamat      : Jl. Uji Pembayaran No. 1",
		"1. CAT 2 — Budi Santoso",
		"QR tiket: https://fayrly.my.id/t/aaa111",
		"2. CAT 2 — Sari Dewi",
		"QR tiket: https://fayrly.my.id/t/bbb222",
		"Halo Budi,",
		"Tiket kamu (2 × CAT 2):",
		"PT Fatamorgana Abadi Indah Harapan Angkasa",
		"Pacific Century Place SCBD",
		"nggak bisa dipindah tangan",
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

func TestTicketEmailHTMLRendersInlineQRAndEscapes(t *testing.T) {
	ticket := sampleTicket()
	ticket.EventTitle = `<script>alert("x")</script>`
	ticket.VenueName = "Arena <Bandung>"
	ticket.Tickets[0].AttendeeName = "Budi <b>"
	page := ticketEmailHTML(ticket)

	if strings.Contains(page, "<script>") {
		t.Fatalf("judul acara tidak di-escape:\n%s", page)
	}
	for _, want := range []string{
		"&lt;script&gt;alert(&#34;x&#34;)&lt;/script&gt;",
		"Arena &lt;Bandung&gt;",
		"Budi &lt;b&gt;",
		"Yay, tiket event kamu berhasil dibeli!",
		"Hai Budi,",
		"No. invoice :",
		"FAY-57c57ebd",
		"11 Desember 2026, 10:45 WIB",
		"Tiket 1 dari 2",
		"Tiket 2 dari 2",
		`src="cid:brand-logo"`,
		`src="cid:ticket-qr-1"`,
		`src="cid:ticket-qr-2"`,
		`href="https://fayrly.my.id/t/aaa111"`,
		`href="https://fayrly.my.id/t/bbb222"`,
		"Lihat e-tiket",
		"PT Fatamorgana Abadi Indah Harapan Angkasa",
		"Pacific Century Place SCBD, Tower A Lt. 12",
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
	for _, want := range []string{"ticket email delivery is in log mode", "budi@fayrly.test", "FAY-57c57ebd", "tickets=2"} {
		if !strings.Contains(out, want) {
			t.Errorf("log tidak memuat %q: %s", want, out)
		}
	}
}

func TestResendMailerPostsInlineQR(t *testing.T) {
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

	ticket := sampleTicket()
	if err := mailer.SendTicket(context.Background(), ticket); err != nil {
		t.Fatalf("SendTicket() error = %v", err)
	}
	if auth != "Bearer re_test_key" {
		t.Fatalf("Authorization = %q", auth)
	}
	if got.From != "Fayrly <tickets@fayrly.my.id>" || len(got.To) != 1 || got.To[0] != "budi@fayrly.test" {
		t.Fatalf("payload pengirim/penerima salah: %+v", got)
	}
	if !strings.Contains(got.Subject, "FAY-57c57ebd") || got.HTML == "" || got.Text == "" {
		t.Fatalf("payload email tidak lengkap: %+v", got)
	}
	if len(got.Attachments) != 3 {
		t.Fatalf("attachments = %d, want 3 (logo + 2 QR)", len(got.Attachments))
	}
	if got.Attachments[0].ContentID != "brand-logo" || got.Attachments[0].Filename != "fayrly-logo.png" {
		t.Fatalf("attachment logo salah: %+v", got.Attachments[0])
	}
	if len(got.Attachments[0].Content) == 0 {
		t.Fatal("logo base64 kosong")
	}
	if got.Attachments[1].ContentID != "ticket-qr-1" || got.Attachments[2].ContentID != "ticket-qr-2" {
		t.Fatalf("content_id salah: %+v", got.Attachments)
	}
	want := base64.StdEncoding.EncodeToString(ticket.Tickets[1].QRPNG)
	if got.Attachments[2].Content != want {
		t.Fatalf("QR base64 tidak cocok")
	}
	if !strings.HasPrefix(string(brandLogoPNG), "\x89PNG") {
		t.Fatal("aset logo bukan PNG yang valid")
	}
}

func TestResendMailerPostsInvoiceWithoutQR(t *testing.T) {
	var got resendTicketPayload
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	mailer.client.Transport = rewriteTransport{target: server.URL, base: http.DefaultTransport}

	if err := mailer.SendInvoice(context.Background(), sampleInvoice()); err != nil {
		t.Fatalf("SendInvoice() error = %v", err)
	}
	if len(got.To) != 1 || got.To[0] != "budi@fayrly.test" {
		t.Fatalf("payload penerima salah: %+v", got)
	}
	if !strings.Contains(got.Subject, "Invoice Fayrly") || !strings.Contains(got.Subject, "FAY-57c57ebd") {
		t.Fatalf("subject invoice salah: %q", got.Subject)
	}
	if !strings.Contains(got.HTML, "Rp300.000") || !strings.Contains(got.Text, "Rp300.000") {
		t.Fatal("invoice harus memuat total pembayaran")
	}
	if len(got.Attachments) != 2 || got.Attachments[0].ContentID != "brand-logo" {
		t.Fatalf("invoice hanya boleh melampirkan logo dan ikon metode: %+v", got.Attachments)
	}
	if got.Attachments[1].ContentID != "pay-icon" || len(got.Attachments[1].Content) == 0 {
		t.Fatalf("ikon metode bayar salah: %+v", got.Attachments[1])
	}
	if !strings.Contains(got.HTML, `src="cid:pay-icon"`) {
		t.Fatal("html invoice harus menampilkan ikon metode bayar")
	}
}

func TestPaymentLogoFollowsMethod(t *testing.T) {
	cases := []struct {
		method      string
		paymentType string
		want        string
	}{
		{"bca_va", "bank_transfer", "bca"},
		{"bni_va", "bank_transfer", "bni"},
		{"bri_va", "bank_transfer", "bri"},
		{"permata_va", "bank_transfer", "permata"},
		{"mandiri_va", "echannel", "mandiri"},
		{"", "echannel", "mandiri"},
		{"qris", "qris", "qris"},
		{"gopay", "gopay", "gopay"},
		{"", "credit_card", "card"},
		{"", "bank_transfer", ""},
		{"shopeepay", "", ""},
	}
	for _, tc := range cases {
		if got := paymentLogoKey(tc.method, tc.paymentType); got != tc.want {
			t.Errorf("paymentLogoKey(%q, %q) = %q, want %q", tc.method, tc.paymentType, got, tc.want)
		}
	}

	invoice := sampleInvoice()
	invoice.PaymentMethod = ""
	invoice.PaymentType = "shopeepay"
	if _, _, ok := invoicePaymentLogo(invoice); ok {
		t.Fatal("metode tanpa logo seharusnya tidak dapat logo")
	}
	if len(invoiceAttachments(invoice)) != 1 {
		t.Fatalf("invoice tanpa logo hanya melampirkan logo: %+v", invoiceAttachments(invoice))
	}

	invoice.PaymentMethod = "bri_va"
	invoice.PaymentType = "bank_transfer"
	logo, meta, ok := invoicePaymentLogo(invoice)
	if !ok || len(logo) == 0 || !strings.HasPrefix(string(logo), "\x89PNG") {
		t.Fatal("logo BRI harus berupa PNG")
	}
	if meta.Name != "BRI" {
		t.Fatalf("nama logo BRI = %q, want BRI", meta.Name)
	}
	if brand, descriptor := paymentMethodParts(invoice); brand != "BRI" || descriptor != "Transfer bank (Virtual Account)" {
		t.Fatalf("metode bayar BRI = %q / %q", brand, descriptor)
	}
	if meta.Width != 22 || meta.Height != 22 {
		t.Fatalf("ukuran logo BRI = %dx%d, want 22x22", meta.Width, meta.Height)
	}
	page := invoiceEmailHTML(invoice)
	if !strings.Contains(page, `src="cid:pay-icon"`) || !strings.Contains(page, `width="22" height="22"`) {
		t.Fatal("html invoice harus memuat logo BRI")
	}
	if !strings.Contains(page, `>BRI</td>`) || !strings.Contains(page, "Transfer bank (Virtual Account)") {
		t.Fatal("html invoice harus menulis BRI di samping logo dan jenis pembayarannya")
	}
	if text := invoiceEmailText(invoice); !strings.Contains(text, "Metode bayar      : BRI — Transfer bank (Virtual Account)") {
		t.Fatalf("teks invoice salah: %q", text)
	}

	invoice.PaymentMethod = "qris"
	invoice.PaymentType = "qris"
	if brand, kind := paymentMethodParts(invoice); brand != "QRIS" || kind != "" {
		t.Fatalf("QRIS tidak boleh ditulis dua kali: %q / %q", brand, kind)
	}
	qrisPage := invoiceEmailHTML(invoice)
	if !strings.Contains(qrisPage, `src="cid:pay-icon"`) {
		t.Fatal("html invoice QRIS harus tetap menampilkan logo")
	}
	if strings.Contains(qrisPage, ">QRIS<") {
		t.Fatal("html invoice tidak boleh menulis QRIS dua kali")
	}

	invoice.PaymentMethod = "bca_va"
	invoice.PaymentType = "bank_transfer"
	page = invoiceEmailHTML(invoice)
	if strings.Contains(page, ">BCA<") {
		t.Fatal("nama BCA tidak boleh dicetak lagi di samping logo wordmark")
	}
	if !strings.Contains(page, "Transfer bank (Virtual Account)") {
		t.Fatal("html invoice harus menulis jenis pembayaran")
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
