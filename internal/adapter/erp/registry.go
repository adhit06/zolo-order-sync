// Package erp sends orders to the tenants' ERP systems. A new tenant is a new
// tenant_*.go file that registers an Adapter.
package erp

import (
	"maps"
	"slices"

	"order-sync/internal/domain"
)

// Adapter turns an order into one tenant's ERP request.
type Adapter interface {
	// Build returns the endpoint path and the JSON body. An error means the
	// order cannot be sent at all, and the ERP is not called. The order has
	// already passed Validate.
	Build(o domain.Order) (path string, body any, err error)
}

var adapters = map[string]Adapter{}

func register(tenantID string, a Adapter) { adapters[tenantID] = a }

// Tenants lists the registered tenants.
func Tenants() []string { return slices.Sorted(maps.Keys(adapters)) }
