package erp

import (
	"errors"
	"strings"
	"unicode"

	"order-sync/internal/domain"
)

func init() { register("tenant_alpha", alpha{}) }

type alpha struct{}

type alphaOrder struct {
	OrderID    string       `json:"order_id"`
	CustomerID string       `json:"Customer_ID"`
	Currency   string       `json:"currency"`
	Items      []alphaItem  `json:"items"`
	Total      domain.Cents `json:"total_cents"`
}

type alphaItem struct {
	SKU       string       `json:"sku"`
	Qty       int64        `json:"qty"`
	LineTotal domain.Cents `json:"line_total_cents"`
}

func (alpha) Build(o domain.Order) (string, any, error) {
	customer := o.Customer.ExternalRef
	if customer == "" {
		customer = strings.Map(func(r rune) rune {
			if r == '+' || unicode.IsSpace(r) {
				return -1
			}
			return r
		}, o.Customer.Phone)
	}
	if customer == "" {
		return "", nil, errors.New("customer has neither an external reference nor a phone number")
	}

	lines, total, err := priceLines(o.Items)
	if err != nil {
		return "", nil, err
	}
	body := alphaOrder{OrderID: o.OrderID, CustomerID: customer, Currency: o.Currency, Total: total}
	for _, l := range lines {
		body.Items = append(body.Items, alphaItem{SKU: l.sku, Qty: l.qty, LineTotal: l.total})
	}
	return "/api/v1/sap-adapter/orders", body, nil
}
