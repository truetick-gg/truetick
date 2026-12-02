package payments

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
)

// MinTopUpUSD / MaxTopUpUSD bound custom top-up amounts (whole dollars).
// Min: Paddle fees eat tiny payments; max: chargeback-risk ceiling at current scale.
const (
	MinTopUpUSD = 5
	MaxTopUpUSD = 100
)

// ErrUnsupportedAmount is returned when amountUSD is outside [MinTopUpUSD, MaxTopUpUSD].
var ErrUnsupportedAmount = errors.New("unsupported top-up amount")

// CheckoutLink is a created Paddle transaction: hosted URL (CLI opens a browser)
// plus the transaction id (the panel opens the Paddle.js overlay with it).
type CheckoutLink struct {
	URL           string
	TransactionID string
}

// Checkout creates Paddle transactions for wallet top-ups with a non-catalog
// (inline) price of an arbitrary whole-dollar amount under one catalog product.
type Checkout struct {
	apiKey    string
	base      string
	productID string
	http      *http.Client
}

// NewCheckout constructs a Checkout client. hc may be nil (uses http.DefaultClient).
func NewCheckout(apiKey, base, productID string, hc *http.Client) *Checkout {
	if hc == nil {
		hc = http.DefaultClient
	}
	return &Checkout{apiKey: apiKey, base: base, productID: productID, http: hc}
}

// CreateCheckout creates a Paddle transaction for amountUSD and returns its hosted
// checkout URL + transaction id, tagging custom_data.account_id so the webhook
// credits the right wallet. tax_mode is intentionally omitted (account default --
// must stay tax-inclusive like the former catalog prices, see spec section 4).
func (c *Checkout) CreateCheckout(ctx context.Context, accountID string, amountUSD int) (CheckoutLink, error) {
	if amountUSD < MinTopUpUSD || amountUSD > MaxTopUpUSD {
		return CheckoutLink{}, ErrUnsupportedAmount
	}
	reqBody, _ := json.Marshal(map[string]any{
		"currency_code":   "USD",
		"collection_mode": "automatic",
		"items": []map[string]any{{
			"quantity": 1,
			"price": map[string]any{
				"description": "Wallet top-up",
				"product_id":  c.productID,
				"unit_price": map[string]string{
					"amount":        strconv.Itoa(amountUSD * 100),
					"currency_code": "USD",
				},
			},
		}},
		"custom_data": map[string]string{"account_id": accountID},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/transactions", bytes.NewReader(reqBody))
	if err != nil {
		return CheckoutLink{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return CheckoutLink{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return CheckoutLink{}, fmt.Errorf("paddle create transaction: status %d", resp.StatusCode)
	}
	var out struct {
		Data struct {
			ID       string `json:"id"`
			Checkout struct {
				URL string `json:"url"`
			} `json:"checkout"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return CheckoutLink{}, err
	}
	if out.Data.Checkout.URL == "" || out.Data.ID == "" {
		return CheckoutLink{}, errors.New("paddle returned no checkout url or transaction id")
	}
	return CheckoutLink{URL: out.Data.Checkout.URL, TransactionID: out.Data.ID}, nil
}
