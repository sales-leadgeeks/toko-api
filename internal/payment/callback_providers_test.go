package payment

import (
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func midtransCallback(t *testing.T, serverKey string, fields map[string]any) []byte {
	t.Helper()
	payload := map[string]any{"order_id": "order-1", "status_code": "200", "gross_amount": "150000.00"}
	for k, v := range fields {
		if v == nil {
			delete(payload, k)
			continue
		}
		payload[k] = v
	}
	str := func(k string) string { s, _ := payload[k].(string); return s }
	sum := sha512.Sum512([]byte(str("order_id") + str("status_code") + str("gross_amount") + serverKey))
	payload["signature_key"] = hex.EncodeToString(sum[:])
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// Midtrans reports a card payment under review with a fraud_status: only an
// accepted (or absent) one makes the payment PAID.
func TestMidtransCallbackStatus(t *testing.T) {
	cases := []struct {
		status, fraud string // fraud "-" sends no fraud_status
		want          string
	}{
		{"settlement", "-", "PAID"},
		{"settlement", "", "PAID"},
		{"settlement", "accept", "PAID"},
		{"settlement", "ACCEPT", "PAID"},
		{"settlement", "challenge", "PENDING"},
		{"settlement", "deny", "PENDING"},
		{"settlement", "something-new", "PENDING"},
		{"capture", "-", "PAID"},
		{"capture", "accept", "PAID"},
		{"capture", "challenge", "PENDING"},
		{"capture", "deny", "PENDING"},
		{"authorize", "accept", "PENDING"},
		{"pending", "accept", "PENDING"},
		{"challenge", "-", "PENDING"},
		{"deny", "accept", "FAILED"},
		{"deny", "deny", "FAILED"},
		{"failure", "accept", "FAILED"},
		{"cancel", "-", "FAILED"},
		{"expire", "-", "EXPIRED"},
		{"refund", "accept", "REFUNDED"},
		{"partial_refund", "accept", "PARTIALLY_REFUNDED"},
		{"something-new", "accept", "PENDING"},
	}
	for _, tc := range cases {
		t.Run(tc.status+"/"+tc.fraud, func(t *testing.T) {
			fields := map[string]any{"transaction_status": tc.status, "fraud_status": tc.fraud}
			if tc.fraud == "-" {
				fields["fraud_status"] = nil
			}
			res, err := (Midtrans{ServerKey: "k"}).VerifyWebhook(nil, midtransCallback(t, "k", fields))
			if err != nil || !res.Valid {
				t.Fatalf("result = %+v err=%v", res, err)
			}
			if res.Status != tc.want {
				t.Fatalf("status = %q, want %q", res.Status, tc.want)
			}
			if res.PaymentRef != "" {
				t.Fatalf("PaymentRef = %q: Midtrans callbacks apply to the latest payment", res.PaymentRef)
			}
		})
	}
}

// Amount is 0 when the callback carries no usable amount, which settlement
// treats as a mismatch.
func TestCallbackAmounts(t *testing.T) {
	midtrans := []struct {
		gross any
		want  int64
	}{
		{"150000.00", 150000}, {"150000", 150000}, {"150000.40", 0}, {nil, 0}, {"", 0},
	}
	for _, tc := range midtrans {
		res, err := (Midtrans{ServerKey: "k"}).VerifyWebhook(nil, midtransCallback(t, "k", map[string]any{"transaction_status": "settlement", "gross_amount": tc.gross}))
		if err != nil || !res.Valid || res.Amount != tc.want {
			t.Errorf("midtrans gross_amount %v: result = %+v err=%v, want amount %d", tc.gross, res, err, tc.want)
		}
	}
	xendit := []struct {
		amount string
		want   int64
	}{
		{`,"amount":150000`, 150000}, {`,"amount":150000.0`, 150000}, {`,"amount":150000.4`, 0}, {``, 0}, {`,"amount":null`, 0},
	}
	for _, tc := range xendit {
		res, err := verifyXendit(Xendit{CallbackToken: "cb"}, "cb", `{"id":"inv-1","external_id":"o","status":"PAID"`+tc.amount+`}`)
		if err != nil || !res.Valid || res.Amount != tc.want {
			t.Errorf("xendit %q: result = %+v err=%v, want amount %d", tc.amount, res, err, tc.want)
		}
	}
}

func verifyXendit(x Xendit, token, body string) (WebhookVerifyResult, error) {
	req := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(body))
	if token != "" {
		req.Header.Set("x-callback-token", token)
	}
	return x.VerifyWebhook(req, []byte(body))
}

func TestXenditCallbackReportsInvoiceID(t *testing.T) {
	res, err := verifyXendit(Xendit{CallbackToken: "cb"}, "cb", `{"id":" inv-9 ","external_id":"order-9","amount":1000,"status":"EXPIRED"}`)
	if err != nil || !res.Valid || res.PaymentRef != "inv-9" || res.OrderID != "order-9" || res.Status != "EXPIRED" {
		t.Fatalf("result = %+v err=%v", res, err)
	}
	// Without an invoice id there is no payment to apply the callback to.
	if res, err := verifyXendit(Xendit{CallbackToken: "cb"}, "cb", `{"external_id":"order-9","amount":1000,"status":"PAID"}`); err == nil {
		t.Fatalf("result = %+v, want an error for a callback without an invoice id", res)
	}
}

// Xendit callbacks authenticate with the callback token only. Without a
// configured token nothing is accepted.
func TestXenditCallbackToken(t *testing.T) {
	body := `{"id":"inv-1","external_id":"order-1","amount":1000,"status":"PAID"}`
	cases := []struct {
		name     string
		provider Xendit
		sent     string
		valid    bool
	}{
		{"matching token", Xendit{SecretKey: "api-key", CallbackToken: "cb"}, "cb", true},
		{"other token", Xendit{SecretKey: "api-key", CallbackToken: "cb"}, "nope", false},
		{"no token sent", Xendit{SecretKey: "api-key", CallbackToken: "cb"}, "", false},
		{"another secret sent", Xendit{SecretKey: "api-key", CallbackToken: "cb"}, "api-key", false},
		{"not configured, another secret sent", Xendit{SecretKey: "api-key"}, "api-key", false},
		{"not configured, nothing sent", Xendit{SecretKey: "api-key"}, "", false},
		{"blank token configured", Xendit{SecretKey: "api-key", CallbackToken: "  "}, "  ", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := verifyXendit(tc.provider, tc.sent, body)
			if err != nil || res.Valid != tc.valid {
				t.Fatalf("result = %+v err=%v, want valid=%v", res, err, tc.valid)
			}
		})
	}
}
