package common

// EmailSender defines the contract for sending emails.
type EmailSender interface {
	Send(to, subject, html string) error
}

// EmailMessage is an email with an HTML and a plain-text part and headers of its
// own, such as List-Unsubscribe.
type EmailMessage struct {
	To      string
	Subject string
	HTML    string
	Text    string
	Headers map[string]string
}

// MessageSender is an EmailSender that can send everything an EmailMessage holds.
type MessageSender interface {
	SendMessage(msg EmailMessage) error
}

// SendEmail sends msg. A sender that is not a MessageSender gets the HTML part only.
func SendEmail(sender EmailSender, msg EmailMessage) error {
	if full, ok := sender.(MessageSender); ok {
		return full.SendMessage(msg)
	}
	return sender.Send(msg.To, msg.Subject, msg.HTML)
}

// InMemoryEmail provides a test-friendly email sender that records messages.
type InMemoryEmail struct {
	Outbox []Email
}

// Email represents a single email message captured by InMemoryEmail.
type Email = EmailMessage

// Send records the email in memory.
func (m *InMemoryEmail) Send(to, subject, html string) error {
	return m.SendMessage(EmailMessage{To: to, Subject: subject, HTML: html})
}

// SendMessage implements MessageSender.
func (m *InMemoryEmail) SendMessage(msg EmailMessage) error {
	if m != nil {
		m.Outbox = append(m.Outbox, msg)
	}
	return nil
}

// NopEmailSender implements EmailSender without performing any action.
type NopEmailSender struct{}

// Send implements EmailSender.
func (NopEmailSender) Send(string, string, string) error { return nil }
