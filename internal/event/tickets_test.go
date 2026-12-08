package event

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalizeAttendees(t *testing.T) {
	got, err := normalizeAttendees([]TicketAttendee{
		{Name: "  Budi Santoso ", Email: " Budi@Fayrly.Test ", Phone: "+62 812-3456-7890"},
	})
	if err != nil {
		t.Fatalf("normalizeAttendees() error = %v", err)
	}
	if got[0].Name != "Budi Santoso" || got[0].Email != "budi@fayrly.test" || got[0].Phone != "+6281234567890" {
		t.Fatalf("attendee tidak dinormalisasi: %+v", got[0])
	}
}

func TestNormalizeAttendeesRejectsIncompleteData(t *testing.T) {
	cases := []struct {
		name     string
		attendee TicketAttendee
		sentinel error
	}{
		{"missing email", TicketAttendee{Name: "Budi", Phone: "081234567890"}, ErrAttendeeDetail},
		{"missing name", TicketAttendee{Email: "budi@fayrly.test", Phone: "081234567890"}, ErrAttendeeDetail},
		{"short phone", TicketAttendee{Name: "Budi", Email: "budi@fayrly.test", Phone: "123"}, ErrAttendeeDetail},
		{"letters in phone", TicketAttendee{Name: "Budi", Email: "budi@fayrly.test", Phone: "0812abc67890"}, ErrAttendeeDetail},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := normalizeAttendees([]TicketAttendee{tc.attendee}); !errors.Is(err, tc.sentinel) {
				t.Fatalf("err = %v, want %v", err, tc.sentinel)
			}
		})
	}
}

func TestNewTicketTokenIsRandomHex(t *testing.T) {
	first, err := newTicketToken()
	if err != nil {
		t.Fatalf("newTicketToken() error = %v", err)
	}
	second, err := newTicketToken()
	if err != nil {
		t.Fatalf("newTicketToken() error = %v", err)
	}
	if len(first) != 64 {
		t.Fatalf("token length = %d, want 64", len(first))
	}
	if first == second {
		t.Fatal("dua token tidak boleh sama")
	}
}

func TestTicketVerifyURL(t *testing.T) {
	service := &Service{verifyBaseURL: "https://fayrly.my.id/"}
	if got, want := service.ticketVerifyURL("abc123"), "https://fayrly.my.id/t/abc123"; got != want {
		t.Fatalf("ticketVerifyURL() = %q, want %q", got, want)
	}
	fallback := &Service{}
	if got, want := fallback.ticketVerifyURL("abc123"), defaultTicketVerifyBaseURL+"/t/abc123"; got != want {
		t.Fatalf("ticketVerifyURL(default) = %q, want %q", got, want)
	}
}

func TestBuildTicketEmailRendersQR(t *testing.T) {
	service := &Service{verifyBaseURL: "https://fayrly.my.id"}
	mail, err := service.buildTicketEmail(ticketEmailData{
		To:            "budi@fayrly.test",
		EventTitle:    "Malam Amal",
		InvoiceNumber: "FAY-123",
		TicketName:    "Reguler",
		Tickets:       []ticketEmailTicket{{Token: "tok123", AttendeeName: "Budi"}},
	})
	if err != nil {
		t.Fatalf("buildTicketEmail() error = %v", err)
	}
	if len(mail.Tickets) != 1 {
		t.Fatalf("tickets = %d, want 1", len(mail.Tickets))
	}
	item := mail.Tickets[0]
	if item.VerifyURL != "https://fayrly.my.id/t/tok123" {
		t.Fatalf("VerifyURL = %q", item.VerifyURL)
	}
	if !strings.HasPrefix(string(item.QRPNG), "\x89PNG") {
		t.Fatal("QR bukan PNG")
	}
}
