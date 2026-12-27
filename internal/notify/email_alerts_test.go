package notify_test

import (
	"context"
	"strings"
	"testing"

	"github.com/noah-isme/backend-toko/internal/common"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/mail"
	"github.com/noah-isme/backend-toko/internal/notify"
)

func TestAlertEmails(t *testing.T) {
	for topic, subject := range map[string]string{
		events.TopicAlertBackInStock: "Kaos Hitam tersedia lagi",
		events.TopicAlertPriceDrop:   "Harga Kaos Hitam turun",
	} {
		t.Run(topic, func(t *testing.T) {
			ev := orderEvent(topic, `{"email":"buyer@example.com"}`)
			outbox := &common.InMemoryEmail{}
			w := &notify.EmailWorker{
				Events: stubEventLoader{event: ev},
				Content: stubContent{ok: true, content: notify.Content{Data: mail.Data{
					Product: &mail.Product{Title: "Kaos Hitam", Price: 75000, PreviousPrice: 99000},
				}}},
				Mail: outbox, Enabled: true,
			}
			if err := w.Handle(context.Background(), taskPayload(t, ev)); err != nil {
				t.Fatalf("handle: %v", err)
			}
			if len(outbox.Outbox) != 1 {
				t.Fatalf("expected one email, got %d", len(outbox.Outbox))
			}
			sent := outbox.Outbox[0]
			if sent.To != "buyer@example.com" {
				t.Errorf("recipient = %q", sent.To)
			}
			if sent.Subject != subject {
				t.Errorf("subject = %q, want %q", sent.Subject, subject)
			}
			if !strings.Contains(sent.HTML, "Rp75.000") {
				t.Errorf("body misses the price: %q", sent.HTML)
			}

			enq := &stubEmailEnqueuer{}
			n := notify.EmailNotifier{Queue: enq, Enabled: true}
			if err := n.Notify(context.Background(), ev); err != nil {
				t.Fatalf("notify: %v", err)
			}
			if len(enq.tasks) != 1 || enq.tasks[0].Topic != topic {
				t.Fatalf("expected one queued %s email, got %v", topic, enq.tasks)
			}
		})
	}
}

func TestEmailNotifierAlertTopicToggle(t *testing.T) {
	enq := &stubEmailEnqueuer{}
	n := notify.EmailNotifier{Queue: enq, Enabled: true, TopicToggles: map[string]bool{events.TopicAlertPriceDrop: false}}
	if err := n.Notify(context.Background(), orderEvent(events.TopicAlertPriceDrop, `{"email":"a@b.c"}`)); err != nil {
		t.Fatalf("notify: %v", err)
	}
	if len(enq.tasks) != 0 {
		t.Fatalf("expected toggle to suppress email, got %v", enq.tasks)
	}
}
