package erp

import (
	"errors"

	"order-sync/internal/domain"
)

type line struct {
	sku   string
	qty   int64
	total domain.Cents
}

// maxTotal keeps the header sum and its tax inside int64.
const maxTotal = domain.Cents(900_000_000_000_000)

// priceLines applies each line's discount and adds them up.
func priceLines(items []domain.Item) ([]line, domain.Cents, error) {
	var total domain.Cents
	lines := make([]line, 0, len(items))
	for _, it := range items {
		unit, err := domain.ParseCents(it.UnitPrice.String())
		if err != nil {
			return nil, 0, err
		}
		discount, err := domain.ParseDiscount(it.DiscountPercent.String())
		if err != nil {
			return nil, 0, err
		}
		net := domain.LineTotal(unit, it.Qty, discount)
		if total += net; total > maxTotal {
			return nil, 0, errors.New("order total is too large")
		}
		lines = append(lines, line{sku: it.SKU, qty: it.Qty, total: net})
	}
	return lines, total, nil
}
