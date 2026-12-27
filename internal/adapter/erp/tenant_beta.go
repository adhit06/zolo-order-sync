package erp

import (
	"fmt"
	"regexp"
	"strconv"

	"order-sync/internal/domain"
)

func init() { register("tenant_beta", beta{}) }

type beta struct{}

// sstBasisPoints is the static 8% sales and service tax.
const sstBasisPoints = 800

// One group of digits, at the end: "CUST-882" -> 882. "CUST-8-82" is ambiguous
// and rejected.
var partnerRef = regexp.MustCompile(`^[^0-9]*([0-9]+)$`)

type betaOrder struct {
	OrderID   string       `json:"order_id"`
	PartnerID int64        `json:"partner_id"`
	Currency  string       `json:"currency"`
	Lines     []betaLine   `json:"order_lines"`
	Untaxed   domain.Cents `json:"amount_untaxed_cents"`
	Tax       domain.Cents `json:"amount_tax_cents"`
	Total     domain.Cents `json:"amount_total_cents"`
}

type betaLine struct {
	SKU      string       `json:"sku"`
	Qty      int64        `json:"qty"`
	Subtotal domain.Cents `json:"price_subtotal_cents"` // tax-exclusive
}

func (beta) Build(o domain.Order) (string, any, error) {
	match := partnerRef.FindStringSubmatch(o.Customer.ExternalRef)
	if match == nil {
		return "", nil, fmt.Errorf("customer reference %q has no partner number", o.Customer.ExternalRef)
	}
	partner, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil {
		return "", nil, fmt.Errorf("customer reference %q has no usable partner number", o.Customer.ExternalRef)
	}

	lines, untaxed, err := priceLines(o.Items)
	if err != nil {
		return "", nil, err
	}
	tax := domain.Percent(untaxed, sstBasisPoints) // on the header total only
	body := betaOrder{
		OrderID: o.OrderID, PartnerID: partner, Currency: o.Currency,
		Untaxed: untaxed, Tax: tax, Total: untaxed + tax,
	}
	for _, l := range lines {
		body.Lines = append(body.Lines, betaLine{SKU: l.sku, Qty: l.qty, Subtotal: l.total})
	}
	return "/api/v2/odoo-adapter/sales-order", body, nil
}
