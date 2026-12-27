package notify

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/mail"
)

// EmailNotifier turns domain events into email-delivery tasks. It never sends
// mail itself: the task carries only the event id and topic, and EmailWorker
// renders and sends it from cmd/worker with retries and a dead-letter queue.
type EmailNotifier struct {
	Queue        EmailEnqueuer
	Enabled      bool
	From         string
	TopicToggles map[string]bool
}

// Notify implements the events.Notifier interface.
func (n EmailNotifier) Notify(ctx context.Context, event dbgen.DomainEvent) error {
	if !n.Enabled || n.Queue == nil {
		return nil
	}
	// Ops-only topics (payment.late) never email the customer, even when a
	// payload happens to carry a recipient.
	if events.IsCustomerSilent(event.Topic) {
		return nil
	}
	if !topicEnabled(n.TopicToggles, event.Topic) {
		return nil
	}
	if !mail.Has(event.Topic) || recipientOf(event) == "" {
		// No mail for this topic, or nobody to send it to.
		return nil
	}
	eventID := uuidFrom(event.ID)
	if eventID == "" {
		return errors.New("email notify: event id is required")
	}
	return n.Queue.EnqueueEmail(ctx, EmailTask{EventID: eventID, Topic: event.Topic}, "email:"+eventID)
}

// recipientOf returns the address in the payload of an event, or "" when it names
// none or cannot be decoded.
func recipientOf(event dbgen.DomainEvent) string {
	var payload map[string]any
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return ""
	}
	return extractRecipient(payload)
}

// MergeShipmentToggles folds the NOTIFY_ON_* shipment flags into the per-topic
// email toggles: a shipment email is sent only when its topic toggle (default
// on) and its NOTIFY_ON_* flag are both enabled. The input map is not modified.
func MergeShipmentToggles(toggles map[string]bool, onShipped, onOutForDelivery, onDelivered bool) map[string]bool {
	merged := make(map[string]bool, len(toggles)+3)
	for topic, enabled := range toggles {
		merged[topic] = enabled
	}
	for topic, flag := range map[string]bool{
		events.TopicShipmentShipped:        onShipped,
		events.TopicShipmentOutForDelivery: onOutForDelivery,
		events.TopicShipmentDelivered:      onDelivered,
	} {
		merged[topic] = topicEnabled(toggles, topic) && flag
	}
	return merged
}

// topicEnabled reports whether a topic is enabled; topics absent from the map
// are enabled.
func topicEnabled(toggles map[string]bool, topic string) bool {
	if toggles == nil {
		return true
	}
	enabled, ok := toggles[topic]
	return !ok || enabled
}

func extractRecipient(payload map[string]any) string {
	keys := []string{"email", "recipient", "userEmail", "customerEmail"}
	for _, key := range keys {
		if val, ok := payload[key]; ok {
			if s, ok := val.(string); ok {
				s = strings.TrimSpace(s)
				if s != "" {
					return s
				}
			}
		}
	}
	return ""
}
