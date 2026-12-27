package domain

import (
	"errors"
	"testing"
	"time"
)

func TestCheckSyncable(t *testing.T) {
	const valid = `{"currency":"MYR","items":[{"sku":"A","qty":1,"unit_price":18.5}]}`
	now := time.Now()

	if err := (OrderRecord{ConfirmedAt: &now, Payload: []byte(valid)}).CheckSyncable(); err != nil {
		t.Fatalf("valid order rejected: %v", err)
	}
	if err := (OrderRecord{Payload: []byte(valid)}).CheckSyncable(); !errors.Is(err, ErrOrderNotConfirmed) {
		t.Fatalf("unconfirmed order: got %v", err)
	}

	for name, payload := range map[string]string{
		"not an object":  `[]`,
		"no currency":    `{"items":[{"sku":"A","qty":1,"unit_price":1}]}`,
		"no items":       `{"currency":"MYR","items":[]}`,
		"no sku":         `{"currency":"MYR","items":[{"qty":1,"unit_price":1}]}`,
		"zero qty":       `{"currency":"MYR","items":[{"sku":"A","qty":0,"unit_price":1}]}`,
		"fractional qty": `{"currency":"MYR","items":[{"sku":"A","qty":1.5,"unit_price":1}]}`,
		"no price":       `{"currency":"MYR","items":[{"sku":"A","qty":1}]}`,
		"sub-cent price": `{"currency":"MYR","items":[{"sku":"A","qty":1,"unit_price":1.005}]}`,
		"big discount":   `{"currency":"MYR","items":[{"sku":"A","qty":1,"unit_price":1,"discount_percent":101}]}`,
	} {
		err := (OrderRecord{ConfirmedAt: &now, Payload: []byte(payload)}).CheckSyncable()
		var invalid *ValidationError
		if !errors.As(err, &invalid) {
			t.Errorf("%s: got %v, want ValidationError", name, err)
		}
	}
}
