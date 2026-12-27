package domain

import (
	"encoding/json"
	"fmt"
	"time"
)

// OrderRecord is a stored order. Payload is kept as raw JSON so the job can
// snapshot exactly what was confirmed.
type OrderRecord struct {
	ID          string
	TenantID    string
	ConfirmedAt *time.Time
	Payload     json.RawMessage
}

// Order is the decoded payload.
type Order struct {
	OrderID  string   `json:"order_id"`
	TenantID string   `json:"tenant_id"`
	Currency string   `json:"currency"`
	Customer Customer `json:"customer"`
	Items    []Item   `json:"items"`
}

type Customer struct {
	Phone       string `json:"phone"`
	ExternalRef string `json:"external_ref"`
}

type Item struct {
	SKU             string      `json:"sku"`
	Qty             int64       `json:"qty"`
	UnitPrice       json.Number `json:"unit_price"` // json.Number keeps the digits as written
	DiscountPercent json.Number `json:"discount_percent"`
}

const maxQty = 1_000_000

// CheckSyncable reports whether the order may be queued. Tenant-specific rules
// are not checked here: they belong to the tenant adapter in the worker.
func (r OrderRecord) CheckSyncable() error {
	if r.ConfirmedAt == nil {
		return ErrOrderNotConfirmed
	}
	var o Order
	if err := json.Unmarshal(r.Payload, &o); err != nil {
		return &ValidationError{Msg: "order data is malformed"}
	}
	// Routing uses the row, the ERP payload uses the JSON: they must agree.
	if o.OrderID != r.ID || o.TenantID != r.TenantID {
		return &ValidationError{Msg: "order data does not match the order"}
	}
	return o.Validate()
}

func (o Order) Validate() error {
	invalid := func(format string, args ...any) error {
		return &ValidationError{Msg: fmt.Sprintf(format, args...)}
	}
	if o.Currency == "" {
		return invalid("currency is missing")
	}
	if len(o.Items) == 0 {
		return invalid("order has no items")
	}
	for i, it := range o.Items {
		line := i + 1
		if it.SKU == "" {
			return invalid("item %d has no SKU", line)
		}
		if it.Qty <= 0 || it.Qty > maxQty {
			return invalid("item %d has an invalid quantity", line)
		}
		unit, err := ParseCents(it.UnitPrice.String())
		if err != nil {
			return invalid("item %d has an invalid unit price", line)
		}
		if int64(unit) > maxGross/it.Qty {
			return invalid("item %d is too large", line)
		}
		if _, err := ParseDiscount(it.DiscountPercent.String()); err != nil {
			return invalid("item %d has an invalid discount", line)
		}
	}
	return nil
}
