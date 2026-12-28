package app

import (
	"time"

	"github.com/noah-isme/backend-toko/internal/alerts"
	"github.com/noah-isme/backend-toko/internal/events"
)

// alertRunners tell customers that a product is back or cheaper: the first finds the
// subscriptions that are due, the second sends their mail.
func (w *wiring) alertRunners() (find, send *alerts.Runner) {
	// Alerts get their own bus with NO Scheduler: alert payloads carry
	// customer PII and are not offered to webhook endpoints. The in-app row is
	// written by the dispatcher itself, so the notifications and push
	// notifiers are not attached either, and the outbox relay skips alert
	// topics (events.RelayTopics).
	alertsBus := &events.Bus{Store: w.queries, Notifiers: []events.Notifier{w.delivery.Email}}
	// Alert emails go through a durable outbox (product_alert_deliveries)
	// drained by its own runner, so claiming subscriptions never waits on
	// delivery. Delivering one now means enqueueing its email-delivery task
	// (cmd/worker sends it); the per-send bound stays sized for the SMTP
	// timeout so it is never the limiting factor.
	alertsMailer := &alerts.Mailer{
		Q:           w.queries,
		Events:      alertsBus,
		SendTimeout: 2*w.Config.SMTPTimeout + 5*time.Second,
		OnError: func(err error) {
			w.Logger.Error().Err(err).Msg("deliver product alert email")
		},
	}
	alertsMailRunner := &alerts.Runner{
		Name:    "product_alert_emails",
		Flusher: alertsMailer,
		OnError: func(err error) {
			w.Logger.Error().Err(err).Msg("drain product alert emails")
		},
		Log: func(res alerts.Result) {
			w.Logger.Debug().Int("attempted", res.Attempted).Int("delivered", res.Delivered).
				Bool("more", res.More).Msg("product alert emails sent")
		},
	}
	alertsDispatcher := &alerts.Dispatcher{
		Pool:     w.Pool,
		Q:        w.queries,
		Home:     w.defaultTenant,
		Mailer:   alertsMailRunner,
		Currency: w.Config.CurrencyCode,
		PerWeek:  w.Config.MarketingPerWeek(),
		OnError: func(err error) {
			w.Logger.Error().Err(err).Msg("product alerts maintenance")
		},
	}
	return &alerts.Runner{
		Name:    "product_alerts",
		Flusher: alertsDispatcher,
		OnError: func(err error) {
			w.Logger.Error().Err(err).Msg("drain product alerts")
		},
		Log: func(res alerts.Result) {
			w.Logger.Debug().Int("events", res.Events).Int("claimed", res.Claimed).Int("notified", res.Notified).
				Int("queued", res.Queued).Bool("more", res.More).Msg("product alerts drained")
		},
	}, alertsMailRunner
}
