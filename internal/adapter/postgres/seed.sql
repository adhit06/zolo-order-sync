-- Demo data for local runs (SEED_ORDERS=true). Not a migration.
INSERT INTO orders (order_id, tenant_id, confirmed_at, payload) VALUES
('ord_998123', 'tenant_alpha', '2026-07-22T08:00:00Z', '{
  "order_id": "ord_998123", "tenant_id": "tenant_alpha", "confirmed_at": "2026-07-22T08:00:00Z",
  "currency": "MYR", "customer": {"phone": "+60123456789", "external_ref": "CUST-882"},
  "items": [
    {"sku": "SKU-MILO-1KG", "qty": 10, "unit_price": 18.5, "discount_percent": 10},
    {"sku": "SKU-NESTUM-500G", "qty": 5, "unit_price": 12.0, "discount_percent": 0}
  ]}'),
-- No external_ref: alpha falls back to the phone number.
('ord_100001', 'tenant_alpha', '2026-07-22T08:05:00Z', '{
  "order_id": "ord_100001", "tenant_id": "tenant_alpha", "currency": "MYR",
  "customer": {"phone": "+60 12 345 6789"},
  "items": [{"sku": "SKU-MILO-1KG", "qty": 1, "unit_price": 18.5, "discount_percent": 0}]}'),
('ord_200001', 'tenant_beta', '2026-07-22T08:10:00Z', '{
  "order_id": "ord_200001", "tenant_id": "tenant_beta", "currency": "MYR",
  "customer": {"phone": "+60123456789", "external_ref": "CUST-882"},
  "items": [{"sku": "SKU-MILO-1KG", "qty": 10, "unit_price": 18.5, "discount_percent": 10}]}'),
-- external_ref without a number: beta must fail it without calling the ERP.
('ord_200002', 'tenant_beta', '2026-07-22T08:15:00Z', '{
  "order_id": "ord_200002", "tenant_id": "tenant_beta", "currency": "MYR",
  "customer": {"phone": "+60123456789", "external_ref": "CUST-ABC"},
  "items": [{"sku": "SKU-MILO-1KG", "qty": 1, "unit_price": 18.5, "discount_percent": 0}]}'),
('ord_300001', 'tenant_alpha', NULL, '{
  "order_id": "ord_300001", "tenant_id": "tenant_alpha", "currency": "MYR",
  "customer": {"phone": "+60123456789"},
  "items": [{"sku": "SKU-MILO-1KG", "qty": 1, "unit_price": 18.5, "discount_percent": 0}]}')
ON CONFLICT (order_id) DO NOTHING;
