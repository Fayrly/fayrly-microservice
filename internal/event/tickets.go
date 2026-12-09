package event

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	qrcode "github.com/skip2/go-qrcode"
	"gorm.io/gorm"
)

var (
	ErrTicketTokenNotFound = errors.New("ticket not found")
	ErrAttendeeCount       = errors.New("attendee count must match ticket quantity")
	ErrAttendeeDetail      = errors.New("attendee data is incomplete")
)

var phonePattern = regexp.MustCompile(`^\+?[0-9]{8,15}$`)

const (
	ticketStatusValid     = "valid"
	ticketStatusCheckedIn = "checked_in"
	ticketStatusInvalid   = "invalid"

	defaultTicketVerifyBaseURL = "https://fayrly.my.id"
)

// TicketAttendee is the buyer-supplied identity of one ticket holder.
type TicketAttendee struct {
	Name  string `json:"name" validate:"required,min=1,max=200"`
	Email string `json:"email" validate:"required,email,max=254"`
	Phone string `json:"phone" validate:"required,min=8,max=20"`
}

// Ticket is one ticket unit inside an order.
type Ticket struct {
	ID            string     `json:"id"`
	OrderID       string     `json:"order_id"`
	EventID       string     `json:"event_id"`
	TicketTypeID  string     `json:"ticket_type_id"`
	Token         string     `json:"token,omitempty"`
	AttendeeName  string     `json:"attendee_name"`
	AttendeeEmail string     `json:"attendee_email,omitempty"`
	AttendeePhone string     `json:"attendee_phone,omitempty"`
	CheckedInAt   *time.Time `json:"checked_in_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
}

// TicketVerification is the public, read-only view of a scanned ticket.
type TicketVerification struct {
	Status        string     `json:"status"`
	EventTitle    string     `json:"event_title"`
	EventStartsAt time.Time  `json:"event_starts_at"`
	VenueName     string     `json:"venue_name"`
	VenueAddress  string     `json:"venue_address"`
	TicketName    string     `json:"ticket_name"`
	AttendeeName  string     `json:"attendee_name"`
	InvoiceNumber string     `json:"invoice_number"`
	CheckedInAt   *time.Time `json:"checked_in_at,omitempty"`
}

// ticketEmailData carries everything needed to email one attendee their tickets.
type ticketEmailData struct {
	To            string
	EventTitle    string
	EventStartsAt time.Time
	VenueName     string
	VenueAddress  string
	InvoiceNumber string
	TicketName    string
	Tickets       []ticketEmailTicket
}

type ticketEmailTicket struct {
	Token        string
	AttendeeName string
}

// invoiceEmailData is the paid order snapshot used for the buyer receipt.
type invoiceEmailData struct {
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

// normalizeAttendees trims the attendee fields and validates phone numbers.
func normalizeAttendees(attendees []TicketAttendee) ([]TicketAttendee, error) {
	out := make([]TicketAttendee, 0, len(attendees))
	for i, attendee := range attendees {
		name := strings.TrimSpace(attendee.Name)
		email := strings.ToLower(strings.TrimSpace(attendee.Email))
		phone := strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(strings.TrimSpace(attendee.Phone))
		if name == "" || email == "" {
			return nil, fmt.Errorf("%w: attendee %d needs a name and email", ErrAttendeeDetail, i+1)
		}
		if !phonePattern.MatchString(phone) {
			return nil, fmt.Errorf("%w: attendee %d phone must be 8-15 digits, optionally starting with +", ErrAttendeeDetail, i+1)
		}
		out = append(out, TicketAttendee{Name: name, Email: email, Phone: phone})
	}
	return out, nil
}

func newTicketToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate ticket token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// insertTickets creates one ticket row (and one QR token) per attendee.
func insertTickets(tx *gorm.DB, orderID, eventID, ticketTypeID string, attendees []TicketAttendee, source string) error {
	for _, attendee := range attendees {
		token, err := newTicketToken()
		if err != nil {
			return err
		}
		if err := tx.Exec(`INSERT INTO event_tickets (id,order_id,event_id,ticket_type_id,token,attendee_name,attendee_email,attendee_phone,source)
			VALUES (?::uuid,?::uuid,?::uuid,?::uuid,?,?,?,?,?)`,
			uuid.NewString(), orderID, eventID, ticketTypeID, token,
			attendee.Name, attendee.Email, attendee.Phone, source).Error; err != nil {
			return err
		}
	}
	return nil
}

func (r *Repository) VerifyTicket(ctx context.Context, token string) (*TicketVerification, error) {
	var row struct {
		Token         string
		AttendeeName  string
		CheckedInAt   *time.Time
		EventTitle    string
		EventStartsAt time.Time
		VenueName     string
		VenueAddress  string
		TicketName    string
		OrderStatus   string
		OrderID       string
	}
	err := r.db.WithContext(ctx).Raw(`SELECT t.token,t.attendee_name,t.checked_in_at,
		e.title AS event_title,e.starts_at AS event_starts_at,e.venue_name,e.venue_address,
		tt.name AS ticket_name,o.status AS order_status,o.id::text AS order_id
		FROM event_tickets t
		JOIN event_ticket_orders o ON o.id=t.order_id
		JOIN events e ON e.id=t.event_id
		JOIN event_ticket_types tt ON tt.id=t.ticket_type_id
		WHERE t.token=?`, token).Scan(&row).Error
	if err != nil {
		return nil, err
	}
	if row.Token == "" {
		return nil, ErrTicketTokenNotFound
	}
	status := ticketStatusInvalid
	switch {
	case row.CheckedInAt != nil:
		status = ticketStatusCheckedIn
	case row.OrderStatus == "paid":
		status = ticketStatusValid
	}
	return &TicketVerification{
		Status:        status,
		EventTitle:    row.EventTitle,
		EventStartsAt: row.EventStartsAt,
		VenueName:     row.VenueName,
		VenueAddress:  row.VenueAddress,
		TicketName:    row.TicketName,
		AttendeeName:  row.AttendeeName,
		InvoiceNumber: makeInvoiceNumber(row.OrderID),
		CheckedInAt:   row.CheckedInAt,
	}, nil
}

// TicketEmails groups a paid order's tickets by attendee email so every
// recipient gets exactly the tickets they hold.
func (r *Repository) TicketEmails(ctx context.Context, orderID string) ([]ticketEmailData, error) {
	var order struct {
		EventTitle    string
		EventStartsAt time.Time
		VenueName     string
		VenueAddress  string
		TicketName    string
	}
	if err := r.db.WithContext(ctx).Raw(`SELECT o.event_title,e.starts_at AS event_starts_at,e.venue_name,e.venue_address,
		tt.name AS ticket_name
		FROM event_ticket_orders o
		JOIN events e ON e.id=o.event_id
		JOIN event_ticket_types tt ON tt.id=o.ticket_type_id
		WHERE o.id=?::uuid`, orderID).Scan(&order).Error; err != nil {
		return nil, err
	}
	if strings.TrimSpace(order.EventTitle) == "" {
		return nil, ErrOrderNotFound
	}

	var rows []struct {
		Token         string
		AttendeeName  string
		AttendeeEmail string
	}
	if err := r.db.WithContext(ctx).Raw(`SELECT token,attendee_name,attendee_email
		FROM event_tickets WHERE order_id=?::uuid ORDER BY created_at,attendee_name`, orderID).Scan(&rows).Error; err != nil {
		return nil, err
	}

	groups := make(map[string]*ticketEmailData)
	order2 := make([]string, 0, len(rows))
	for _, row := range rows {
		email := strings.ToLower(strings.TrimSpace(row.AttendeeEmail))
		if email == "" {
			continue
		}
		group, ok := groups[email]
		if !ok {
			group = &ticketEmailData{
				To:            email,
				EventTitle:    order.EventTitle,
				EventStartsAt: order.EventStartsAt,
				VenueName:     order.VenueName,
				VenueAddress:  order.VenueAddress,
				InvoiceNumber: makeInvoiceNumber(orderID),
				TicketName:    order.TicketName,
			}
			groups[email] = group
			order2 = append(order2, email)
		}
		group.Tickets = append(group.Tickets, ticketEmailTicket{Token: row.Token, AttendeeName: row.AttendeeName})
	}

	emails := make([]ticketEmailData, 0, len(order2))
	for _, email := range order2 {
		emails = append(emails, *groups[email])
	}
	return emails, nil
}

// InvoiceEmailData loads the buyer address and the amounts of a paid order. The
// invoice goes to the buyer, not to the ticket holders, so a shared inbox still
// gets one receipt.
func (r *Repository) InvoiceEmailData(ctx context.Context, orderID string) (*invoiceEmailData, error) {
	var row struct {
		BuyerEmail    string
		EventTitle    string
		TicketName    string
		Quantity      int
		UnitPrice     int64
		TotalAmount   int64
		Currency      string
		PaymentType   string
		PaymentMethod string
		PaidAt        time.Time
		EventStartsAt time.Time
		VenueName     string
		VenueAddress  string
	}
	err := r.db.WithContext(ctx).Raw(`SELECT o.buyer_email,o.event_title,o.ticket_name,o.quantity,o.unit_price,
		o.gross_amount AS total_amount,btrim(o.currency) AS currency,o.payment_type,o.payment_method,
		o.updated_at AS paid_at,e.starts_at AS event_starts_at,e.venue_name,e.venue_address
		FROM event_ticket_orders o JOIN events e ON e.id=o.event_id
		WHERE o.id=?::uuid`, orderID).Scan(&row).Error
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(row.EventTitle) == "" {
		return nil, ErrOrderNotFound
	}
	return &invoiceEmailData{
		To:            strings.ToLower(strings.TrimSpace(row.BuyerEmail)),
		InvoiceNumber: makeInvoiceNumber(orderID),
		EventTitle:    row.EventTitle,
		EventStartsAt: row.EventStartsAt,
		VenueName:     row.VenueName,
		VenueAddress:  row.VenueAddress,
		TicketName:    row.TicketName,
		Quantity:      row.Quantity,
		UnitPrice:     row.UnitPrice,
		TotalAmount:   row.TotalAmount,
		Currency:      row.Currency,
		PaymentType:   row.PaymentType,
		PaymentMethod: row.PaymentMethod,
		PaidAt:        row.PaidAt,
	}, nil
}

// buildTicketEmail renders an attendee's tickets, including a scannable QR per
// ticket that points at the public verification page.
func (s *Service) buildTicketEmail(data ticketEmailData) (TicketEmail, error) {
	mail := TicketEmail{
		To:            data.To,
		EventTitle:    data.EventTitle,
		InvoiceNumber: data.InvoiceNumber,
		TicketName:    data.TicketName,
		EventStartsAt: data.EventStartsAt,
		VenueName:     data.VenueName,
		VenueAddress:  data.VenueAddress,
	}
	for _, ticket := range data.Tickets {
		verifyURL := s.ticketVerifyURL(ticket.Token)
		png, err := qrcode.Encode(verifyURL, qrcode.Medium, 360)
		if err != nil {
			return TicketEmail{}, fmt.Errorf("encode ticket qr: %w", err)
		}
		mail.Tickets = append(mail.Tickets, TicketEmailItem{
			AttendeeName: ticket.AttendeeName,
			VerifyURL:    verifyURL,
			QRPNG:        png,
		})
	}
	return mail, nil
}

func (s *Service) ticketVerifyURL(token string) string {
	base := s.verifyBaseURL
	if base == "" {
		base = defaultTicketVerifyBaseURL
	}
	return strings.TrimRight(base, "/") + "/t/" + url.PathEscape(token)
}

func (s *Service) VerifyTicket(ctx context.Context, token string) (*TicketVerification, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, ErrTicketTokenNotFound
	}
	return s.repo.VerifyTicket(ctx, token)
}
