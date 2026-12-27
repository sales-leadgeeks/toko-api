package common

import (
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func smtpSenderTo(t *testing.T, server *fakeSMTPServer) *SMTPSender {
	t.Helper()
	host, port := server.addr()
	sender, err := NewSMTPSender(SMTPSender{Host: host, Port: port, From: "Toko <no-reply@toko.local>", Timeout: 5 * time.Second})
	require.NoError(t, err)
	return sender
}

func TestSMTPSenderDeliversBothPartsAndHeaders(t *testing.T) {
	server := newFakeSMTPServer(t, false)
	text := "Halo Budi,\n\nRp150.000 ✓ " + strings.Repeat("panjang ", 200)
	html := "<p>Halo <b>Budi</b> ✓</p>"
	require.NoError(t, SendEmail(smtpSenderTo(t, server), EmailMessage{
		To: "budi@example.com", Subject: "Pesanan diterima ✓", HTML: html, Text: text,
		Headers: map[string]string{
			"List-Unsubscribe": "<https://api.example.com/u?token=x>",
			"X-Injected":       "a\r\nBcc: other@example.com",
		},
	}))

	msg, err := mail.ReadMessage(strings.NewReader(server.message()))
	require.NoError(t, err)
	require.Equal(t, "budi@example.com", msg.Header.Get("To"))
	require.Equal(t, "<https://api.example.com/u?token=x>", msg.Header.Get("List-Unsubscribe"))
	require.Empty(t, msg.Header.Get("Bcc"))
	require.Empty(t, msg.Header.Get("X-Injected"))
	mediaType, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	require.NoError(t, err)
	require.Equal(t, "multipart/alternative", mediaType)

	parts := multipart.NewReader(msg.Body, params["boundary"]) // decodes quoted-printable
	for _, want := range []struct{ contentType, body string }{
		{`text/plain; charset="UTF-8"`, text},
		{`text/html; charset="UTF-8"`, html},
	} {
		part, err := parts.NextPart()
		require.NoError(t, err)
		require.Equal(t, want.contentType, part.Header.Get("Content-Type"))
		body, err := io.ReadAll(part)
		require.NoError(t, err)
		require.Equal(t, want.body, strings.ReplaceAll(string(body), "\r\n", "\n"))
	}
	_, err = parts.NextPart()
	require.ErrorIs(t, err, io.EOF)

	for _, line := range strings.Split(server.message(), "\n") {
		require.LessOrEqual(t, len(line), 998, "SMTP limits the length of a line")
	}
}

func TestSendMessageRejectsInvalidRecipient(t *testing.T) {
	err := smtpSenderTo(t, newFakeSMTPServer(t, false)).SendMessage(EmailMessage{To: "not an address"})
	require.ErrorIs(t, err, ErrInvalidRecipient)
}

// A relay that hangs up after it accepted the message has the message.
func TestSMTPSenderSucceedsOnceTheMessageIsAccepted(t *testing.T) {
	server := newFakeSMTPServer(t, false)
	server.hangUpOnQuit = true
	require.NoError(t, smtpSenderTo(t, server).Send("budi@example.com", "Halo", "isi"))
	require.Contains(t, server.message(), "isi")
}

type htmlOnlySender struct{ to, subject, html string }

func (s *htmlOnlySender) Send(to, subject, html string) error {
	s.to, s.subject, s.html = to, subject, html
	return nil
}

func TestSendEmailFallsBackToHTML(t *testing.T) {
	sender := &htmlOnlySender{}
	require.NoError(t, SendEmail(sender, EmailMessage{To: "budi@example.com", Subject: "Halo", HTML: "<p>isi</p>", Text: "isi"}))
	require.Equal(t, htmlOnlySender{to: "budi@example.com", subject: "Halo", html: "<p>isi</p>"}, *sender)
}
