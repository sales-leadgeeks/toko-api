package obs

import (
	"fmt"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
)

var (
	domainOnce sync.Once

	// PaymentIntentTotal counts payment intent creation attempts.
	PaymentIntentTotal *prometheus.CounterVec
	// PaymentWebhookTotal counts inbound payment webhook processing outcomes.
	PaymentWebhookTotal *prometheus.CounterVec
	// PaymentLateTotal counts PAID callbacks for orders that were no longer
	// payable (EXPIRED/CANCELLED); each one needs a manual refund.
	PaymentLateTotal *prometheus.CounterVec
	// ShippingWebhookTotal counts inbound shipping webhook processing outcomes.
	ShippingWebhookTotal *prometheus.CounterVec
	// WebhookDeliveriesTotal tracks webhook dispatch outcomes.
	WebhookDeliveriesTotal *prometheus.CounterVec
	// WebhookAttemptLatency records delivery attempt latency in milliseconds.
	WebhookAttemptLatency *prometheus.HistogramVec
	// WebhookDispatchAttempts counts dispatcher attempts regardless of outcome.
	WebhookDispatchAttempts prometheus.Counter
	// WebhookDispatchDLQ counts deliveries moved to dead-letter queue.
	WebhookDispatchDLQ prometheus.Counter
	// LockFailOpenTotal counts operations that ran without their distributed
	// lock because the lock store (Redis) failed.
	LockFailOpenTotal *prometheus.CounterVec
	// IdempotencyFailOpenTotal counts requests served without an idempotency
	// key because the idempotency store (Redis) failed.
	IdempotencyFailOpenTotal prometheus.Counter
	// PaymentRefundNeededTotal counts captured payments the shop has to return
	// by hand, by reason (RefundReason* constants).
	PaymentRefundNeededTotal *prometheus.CounterVec
	// PaymentAmountMismatchTotal counts PAID callbacks refused because their
	// amount is missing or differs from the payment's amount.
	PaymentAmountMismatchTotal *prometheus.CounterVec
)

// Reasons reported on PaymentRefundNeededTotal.
const (
	// RefundReasonOrderNotPayable: a payment was captured for an order that is
	// no longer PENDING_PAYMENT (late or second payment; payment.late event).
	RefundReasonOrderNotPayable = "order_not_payable"
	// RefundReasonOrderCancelled: an admin cancelled a paid order.
	RefundReasonOrderCancelled = "order_cancelled"
	// RefundReasonRefundFailed: a gateway gave up a refund it had accepted.
	RefundReasonRefundFailed = "refund_failed"
)

// RefundNeededProviders and RefundNeededReasons are the label values
// pre-initialised on PaymentRefundNeededTotal, so the first event shows up as
// a non-zero increase(). "manual" is the provider of a transfer an admin
// confirmed for an order without a payment.
var (
	RefundNeededProviders = []string{"midtrans", "xendit", "stub", "manual"}
	RefundNeededReasons   = []string{RefundReasonOrderNotPayable, RefundReasonOrderCancelled, RefundReasonRefundFailed}
)

// AmountMismatchProviders are the pre-initialised label values of
// PaymentAmountMismatchTotal: the providers that send callbacks.
var AmountMismatchProviders = []string{"midtrans", "xendit", "stub"}

// MustRegisterDomainMetrics initialises and registers domain-specific Prometheus collectors.
func MustRegisterDomainMetrics(namespace string, reg prometheus.Registerer) {
	domainOnce.Do(func() {
		if reg == nil {
			reg = prometheus.DefaultRegisterer
		}
		registerCheckoutMetrics(namespace, reg)
		registerAuthMetrics(namespace, reg)
		registerStreamMetrics(namespace, reg)
		registerLoyaltyMetrics(namespace, reg)
		PaymentIntentTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "payment_intent_total",
			Help:      "Count of payment intent processing outcomes.",
		}, []string{"provider", "channel", "result"})
		PaymentWebhookTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "payment_webhook_total",
			Help:      "Count of processed payment webhooks by outcome.",
		}, []string{"provider", "result"})
		PaymentLateTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "payment_late_total",
			Help:      "Count of payments received for orders that had already expired or been cancelled.",
		}, []string{"provider"})
		ShippingWebhookTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "shipping_webhook_total",
			Help:      "Count of processed shipping webhooks by outcome.",
		}, []string{"courier", "result"})
		WebhookDeliveriesTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "webhook_deliveries_total",
			Help:      "Count of webhook delivery outcomes.",
		}, []string{"result"})
		WebhookAttemptLatency = prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace,
			Name:      "webhook_attempt_duration_ms",
			Help:      "Latency for webhook delivery attempts in milliseconds.",
			Buckets:   []float64{10, 25, 50, 100, 250, 500, 1000, 1500, 2500, 5000},
		}, []string{"result"})
		WebhookDispatchAttempts = prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "webhook_dispatch_attempts_total",
			Help:      "Total number of webhook dispatch attempts.",
		})
		WebhookDispatchDLQ = prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "webhook_dispatch_dlq_total",
			Help:      "Number of webhook deliveries moved to the dead-letter queue.",
		})
		LockFailOpenTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "lock_fail_open_total",
			Help:      "Operations that ran without their distributed lock because the lock store failed.",
		}, []string{"scope"})
		IdempotencyFailOpenTotal = prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "idempotency_fail_open_total",
			Help:      "Requests served without an idempotency key because the idempotency store failed.",
		})
		PaymentRefundNeededTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "payment_refund_needed_total",
			Help:      "Captured payments that must be refunded by hand, by reason (late payment, or a paid order cancelled by an admin).",
		}, []string{"provider", "reason"})
		PaymentAmountMismatchTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "payment_amount_mismatch_total",
			Help:      "PAID callbacks refused because the amount is missing or differs from the payment's amount.",
		}, []string{"provider"})

		mustRegisterCollector(reg, PaymentIntentTotal, func(existing prometheus.Collector) {
			if v, ok := existing.(*prometheus.CounterVec); ok {
				PaymentIntentTotal = v
			}
		})
		mustRegisterCollector(reg, PaymentWebhookTotal, func(existing prometheus.Collector) {
			if v, ok := existing.(*prometheus.CounterVec); ok {
				PaymentWebhookTotal = v
			}
		})
		mustRegisterCollector(reg, PaymentLateTotal, func(existing prometheus.Collector) {
			if v, ok := existing.(*prometheus.CounterVec); ok {
				PaymentLateTotal = v
			}
		})
		mustRegisterCollector(reg, ShippingWebhookTotal, func(existing prometheus.Collector) {
			if v, ok := existing.(*prometheus.CounterVec); ok {
				ShippingWebhookTotal = v
			}
		})
		mustRegisterCollector(reg, WebhookDeliveriesTotal, func(existing prometheus.Collector) {
			if v, ok := existing.(*prometheus.CounterVec); ok {
				WebhookDeliveriesTotal = v
			}
		})
		mustRegisterCollector(reg, WebhookAttemptLatency, func(existing prometheus.Collector) {
			if v, ok := existing.(*prometheus.HistogramVec); ok {
				WebhookAttemptLatency = v
			}
		})
		mustRegisterCollector(reg, WebhookDispatchAttempts, func(existing prometheus.Collector) {
			if v, ok := existing.(prometheus.Counter); ok {
				WebhookDispatchAttempts = v
			}
		})
		mustRegisterCollector(reg, WebhookDispatchDLQ, func(existing prometheus.Collector) {
			if v, ok := existing.(prometheus.Counter); ok {
				WebhookDispatchDLQ = v
			}
		})
		mustRegisterCollector(reg, LockFailOpenTotal, func(existing prometheus.Collector) {
			if v, ok := existing.(*prometheus.CounterVec); ok {
				LockFailOpenTotal = v
			}
		})
		mustRegisterCollector(reg, IdempotencyFailOpenTotal, func(existing prometheus.Collector) {
			if v, ok := existing.(prometheus.Counter); ok {
				IdempotencyFailOpenTotal = v
			}
		})
		mustRegisterCollector(reg, PaymentRefundNeededTotal, func(existing prometheus.Collector) {
			if v, ok := existing.(*prometheus.CounterVec); ok {
				PaymentRefundNeededTotal = v
			}
		})
		mustRegisterCollector(reg, PaymentAmountMismatchTotal, func(existing prometheus.Collector) {
			if v, ok := existing.(*prometheus.CounterVec); ok {
				PaymentAmountMismatchTotal = v
			}
		})
		// Pre-initialise the known scope so the first fail-open event shows up
		// as a non-zero increase() instead of a series appearing at 1.
		LockFailOpenTotal.WithLabelValues(LockScopePaymentIntent)
		for _, provider := range RefundNeededProviders {
			for _, reason := range RefundNeededReasons {
				PaymentRefundNeededTotal.WithLabelValues(provider, reason)
			}
		}
		for _, provider := range AmountMismatchProviders {
			PaymentAmountMismatchTotal.WithLabelValues(provider)
		}
	})
}

// IncPaymentAmountMismatch records one refused PAID callback. It is a no-op
// until MustRegisterDomainMetrics has run.
func IncPaymentAmountMismatch(provider string) {
	if PaymentAmountMismatchTotal != nil {
		PaymentAmountMismatchTotal.WithLabelValues(provider).Inc()
	}
}

// IncPaymentRefundNeeded records one refund-needed payment. It is a no-op
// until MustRegisterDomainMetrics has run.
func IncPaymentRefundNeeded(provider, reason string) {
	if PaymentRefundNeededTotal != nil {
		PaymentRefundNeededTotal.WithLabelValues(provider, reason).Inc()
	}
}

// LockScopePaymentIntent labels lock fail-open events of payment intent creation.
const LockScopePaymentIntent = "payment_intent"

// IncLockFailOpen records that scope ran without its lock. It is a no-op until
// MustRegisterDomainMetrics has run.
func IncLockFailOpen(scope string) {
	if LockFailOpenTotal != nil {
		LockFailOpenTotal.WithLabelValues(scope).Inc()
	}
}

// IncIdempotencyFailOpen records a request served without an idempotency key.
// It is a no-op until MustRegisterDomainMetrics has run.
func IncIdempotencyFailOpen() {
	if IdempotencyFailOpenTotal != nil {
		IdempotencyFailOpenTotal.Inc()
	}
}

func mustRegisterCollector(reg prometheus.Registerer, collector prometheus.Collector, reuse func(prometheus.Collector)) {
	if err := reg.Register(collector); err != nil {
		if are, ok := err.(prometheus.AlreadyRegisteredError); ok {
			if reuse != nil {
				reuse(are.ExistingCollector)
			}
			return
		}
		panic(fmt.Errorf("register domain metric: %w", err))
	}
}
