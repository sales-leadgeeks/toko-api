package payment

import (
	"net/http"

	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/config"
	"github.com/noah-isme/backend-toko/internal/resilience"
)

// NewProviders returns all payment gateways by name, each with a circuit breaker.
func NewProviders(cfg *config.Config, logger zerolog.Logger) map[string]Provider {
	client := func(target string) *http.Client {
		return NewHTTPClient(resilience.NewBreaker(cfg.CircuitPaymentMinReq, cfg.CircuitPaymentFailureRate, cfg.CircuitPaymentOpenFor).
			WithTarget(target).WithLogger(logger))
	}
	return map[string]Provider{
		"midtrans": Midtrans{ServerKey: cfg.MidtransServerKey, BaseURL: cfg.MidtransBaseURL, Sandbox: cfg.PaymentSandbox, HTTPClient: client("payment-midtrans")},
		"xendit": Xendit{
			SecretKey: cfg.XenditSecretKey, BaseURL: cfg.XenditBaseURL, CallbackToken: cfg.XenditCallbackToken, HTTPClient: client("payment-xendit"),
		},
		"stub": Midtrans{Stub: true, Sandbox: true},
	}
}
