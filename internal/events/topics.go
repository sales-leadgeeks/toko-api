package events

// Topic constants for domain events emitted by the platform.
const (
	TopicOrderCreated   = "order.created"
	TopicOrderPaid      = "order.paid"
	TopicOrderCanceled  = "order.canceled"
	TopicPaymentFailed  = "payment.failed"
	TopicPaymentExpired = "payment.expired"
	// TopicPaymentLate is emitted when a payment is captured for an order that
	// already expired or was cancelled. It is an ops signal (manual refund) and
	// deliberately not in DefaultTopics: it must never reach the customer, so
	// its payload carries no email.
	TopicPaymentLate = "payment.late"
	// TopicPaymentProofUnreviewed is emitted when the checkout-expiry job
	// expires an order whose customer uploaded a transfer proof that no admin
	// confirmed: the money was probably sent and needs review or a refund. Ops
	// only, like payment.late; its payload carries no email.
	TopicPaymentProofUnreviewed = "payment.proof_unreviewed"
	TopicShipmentShipped        = "shipment.shipped"
	TopicShipmentOutForDelivery = "shipment.out_for_delivery"
	TopicShipmentDelivered      = "shipment.delivered"
	// Return topics follow a return through its statuses. Like payment events
	// they carry the order as the aggregate id, and the return in the payload.
	TopicReturnRequested = "return.requested"
	TopicReturnApproved  = "return.approved"
	TopicReturnRejected  = "return.rejected"
	TopicReturnReceived  = "return.received"
	TopicReturnCanceled  = "return.canceled"
	// TopicReturnRefunded is emitted once the refund of a return is on record. A
	// refund the gateway refused emits nothing: staff see it and try again.
	TopicReturnRefunded = "return.refunded"
	// Alert topics are emitted only on the dedicated alerts bus (no webhook
	// scheduler); see internal/alerts.
	TopicAlertBackInStock = "alert.back_in_stock"
	TopicAlertPriceDrop   = "alert.price_drop"
	// TopicCartReminder reminds a customer of a cart they left (internal/marketing).
	TopicCartReminder = "cart.reminder"

	// Catalog topics, emitted by the admin catalog handlers (single, bulk and
	// import paths) through Bus.EmitForTenant so webhook deliveries are scoped
	// to the owning tenant. They carry no customer data and are deliberately not
	// part of DefaultTopics (no notification templates or toggles).
	TopicProductPriceChanged  = "product.price_changed"
	TopicProductStockChanged  = "product.stock_changed"
	TopicProductStatusChanged = "product.status_changed"
)

// DefaultTopics returns the canonical list of topics that support notifications.
func DefaultTopics() []string {
	return []string{
		TopicOrderCreated,
		TopicOrderPaid,
		TopicOrderCanceled,
		TopicPaymentFailed,
		TopicPaymentExpired,
		TopicShipmentShipped,
		TopicShipmentOutForDelivery,
		TopicShipmentDelivered,
		TopicReturnRequested,
		TopicReturnApproved,
		TopicReturnRejected,
		TopicReturnReceived,
		TopicReturnCanceled,
		TopicReturnRefunded,
		TopicAlertBackInStock,
		TopicAlertPriceDrop,
		TopicCartReminder,
	}
}

// RelayTopics are the topics the outbox relay re-dispatches: DefaultTopics
// without the alert topics, plus the topics whose only consumers are the webhook
// endpoints of the store: payment.late, payment.proof_unreviewed and product.*. Alert events are inserted by internal/alerts in
// its own transaction and delivered through their own durable outbox
// (product_alert_deliveries) on a bus with only the email notifier; the
// relay's bus would also schedule webhooks (alert payloads carry customer
// PII) and write a second in-app notification.
func RelayTopics() []string {
	out := make([]string, 0, len(DefaultTopics()))
	for _, topic := range DefaultTopics() {
		if topic == TopicAlertBackInStock || topic == TopicAlertPriceDrop {
			continue
		}
		out = append(out, topic)
	}
	return append(out, TopicPaymentLate, TopicPaymentProofUnreviewed, TopicProductPriceChanged, TopicProductStockChanged, TopicProductStatusChanged)
}

// IsCustomerOnly reports whether a topic is a message to one customer and nothing
// that happened in the store. Webhook endpoints never receive it.
func IsCustomerOnly(topic string) bool { return topic == TopicCartReminder }

// IsCustomerSilent reports whether a topic is an internal/ops signal that must
// never produce a customer notification, whatever its payload carries.
func IsCustomerSilent(topic string) bool {
	return topic == TopicPaymentLate || topic == TopicPaymentProofUnreviewed
}
