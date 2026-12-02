package payments

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCreateCheckoutPostsNonCatalogPriceAndParses(t *testing.T) {
	var gotAuth, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"txn_1","status":"ready","checkout":{"url":"https://checkout.paddle.com/?_ptxn=txn_1"}}}`))
	}))
	defer srv.Close()
	c := NewCheckout("sk_test", srv.URL, "pro_wallet", srv.Client())
	link, err := c.CreateCheckout(context.Background(), "acc-1", 7)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	url := link.URL
	if url != "https://checkout.paddle.com/?_ptxn=txn_1" {
		t.Fatalf("url = %q", url)
	}
	if link.TransactionID != "txn_1" {
		t.Fatalf("transaction id = %q", link.TransactionID)
	}
	if gotAuth != "Bearer sk_test" {
		t.Fatalf("auth = %q", gotAuth)
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(gotBody), &body)
	if !strings.Contains(gotBody, "pro_wallet") || !strings.Contains(gotBody, "acc-1") {
		t.Fatalf("body missing price/account: %s", gotBody)
	}
	if body["collection_mode"] != "automatic" {
		t.Fatalf("collection_mode = %v", body["collection_mode"])
	}
	var parsed struct {
		CurrencyCode string `json:"currency_code"`
		Items        []struct {
			Quantity int `json:"quantity"`
			Price    struct {
				Description string `json:"description"`
				ProductID   string `json:"product_id"`
				UnitPrice   struct {
					Amount       string `json:"amount"`
					CurrencyCode string `json:"currency_code"`
				} `json:"unit_price"`
			} `json:"price"`
		} `json:"items"`
		CustomData struct {
			AccountID string `json:"account_id"`
		} `json:"custom_data"`
	}
	if err := json.Unmarshal([]byte(gotBody), &parsed); err != nil {
		t.Fatalf("body: %v\n%s", err, gotBody)
	}
	if parsed.CurrencyCode != "USD" {
		t.Fatalf("currency: %s", gotBody)
	}
	if len(parsed.Items) != 1 || parsed.Items[0].Quantity != 1 {
		t.Fatalf("items: %s", gotBody)
	}
	p := parsed.Items[0].Price
	// $7 → "700" cents; product from config; NO tax_mode key (account default).
	if p.ProductID != "pro_wallet" || p.UnitPrice.Amount != "700" || p.UnitPrice.CurrencyCode != "USD" {
		t.Fatalf("price: %+v", p)
	}
	if strings.Contains(gotBody, "tax_mode") {
		t.Fatalf("tax_mode must be absent (account default, spec §4): %s", gotBody)
	}
	if p.Description == "" {
		t.Fatalf("price.description empty: %s", gotBody)
	}
	if parsed.CustomData.AccountID != "acc-1" {
		t.Fatalf("custom_data: %s", gotBody)
	}
}

func TestCreateCheckoutBounds(t *testing.T) {
	// Out-of-bounds must fail BEFORE any HTTP call (base URL is unusable on purpose).
	c := NewCheckout("sk", "http://unused.invalid", "pro_wallet", http.DefaultClient)
	if _, err := c.CreateCheckout(context.Background(), "acc-1", 4); !errors.Is(err, ErrUnsupportedAmount) {
		t.Fatal("expected error for unsupported amount")
	}
	for _, amt := range []int{0, -5, 101, 1000} {
		if _, err := c.CreateCheckout(context.Background(), "acc-1", amt); !errors.Is(err, ErrUnsupportedAmount) {
			t.Fatalf("amount %d: err = %v, want ErrUnsupportedAmount", amt, err)
		}
	}
}

func TestCreateCheckoutBoundaryAmountsPass(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"id":"txn_b","checkout":{"url":"https://checkout.paddle.com/?_ptxn=txn_b"}}}`))
	}))
	defer srv.Close()
	c := NewCheckout("sk", srv.URL, "pro_wallet", srv.Client())
	for _, amt := range []int{MinTopUpUSD, MaxTopUpUSD} {
		if _, err := c.CreateCheckout(context.Background(), "acc-1", amt); err != nil {
			t.Fatalf("amount %d: %v", amt, err)
		}
	}
}

func TestCreateCheckoutPaddleError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"error":{"detail":"bad product"}}`))
	}))
	defer srv.Close()
	c := NewCheckout("sk", srv.URL, "pro_wallet", srv.Client())
	if _, err := c.CreateCheckout(context.Background(), "acc-1", 10); err == nil {
		t.Fatal("expected error on non-2xx")
	}
}

func TestCreateCheckoutMissingIDOrURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"id":"","checkout":{"url":""}}}`))
	}))
	defer srv.Close()
	c := NewCheckout("sk", srv.URL, "pro_wallet", srv.Client())
	if _, err := c.CreateCheckout(context.Background(), "acc-1", 10); err == nil {
		t.Fatal("expected error when paddle returns no url/id")
	}
}
