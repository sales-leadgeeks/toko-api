package main

import (
	"os"
	"path/filepath"
	"testing"
)

func writeQueryFile(t *testing.T, name, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCheckFileCatchesMultilineAdminReadWithoutTenant(t *testing.T) {
	path := writeQueryFile(t, "admin_orders.sql", `-- name: AdminListOrders :many
SELECT o.id,
       o.status
FROM orders o
WHERE o.status = $1;
`)

	ok, err := checkFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("expected an unscoped admin query to fail")
	}
}

func TestCheckFileAllowsTenantScopedAdminRead(t *testing.T) {
	path := writeQueryFile(t, "admin_orders.sql", `-- name: AdminListOrders :many
SELECT o.id,
       o.status
FROM orders o
WHERE o.tenant_id = sqlc.arg(tenant_id)
  AND o.status = $1;
`)

	ok, err := checkFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("expected a tenant-scoped admin query to pass")
	}
}

func TestCheckFileCatchesAdminUpdateAndDelete(t *testing.T) {
	path := writeQueryFile(t, "admin_vouchers.sql", `-- name: AdminUpdateVoucher :exec
UPDATE vouchers
SET used_count = used_count + 1
WHERE code = $1;

-- name: AdminDeleteVoucher :exec
DELETE FROM vouchers
WHERE code = $1;
`)

	ok, err := checkFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("expected unscoped admin update/delete queries to fail")
	}
}

func TestCheckFileLeavesNonAdminQueriesOutOfBound(t *testing.T) {
	path := writeQueryFile(t, "orders.sql", `-- name: GetOrderByID :one
SELECT *
FROM orders
WHERE id = $1;
`)

	ok, err := checkFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("expected non-admin query files to remain outside this bounded check")
	}
}

func TestCheckFileCatchesUnscopedCTEAdminRead(t *testing.T) {
	path := writeQueryFile(t, "admin_reports.sql", `-- name: AdminReportFirstOrders :many
WITH first_orders AS (
    SELECT o.user_id, MIN(o.created_at) AS first_at
    FROM orders o
    GROUP BY o.user_id
)
SELECT user_id, first_at FROM first_orders;
`)

	ok, err := checkFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("expected an unscoped CTE admin query to fail")
	}
}

func TestCheckFileAllowsTenantScopedCTEAdminRead(t *testing.T) {
	path := writeQueryFile(t, "admin_reports.sql", `-- name: AdminReportFirstOrders :many
WITH first_orders AS (
    SELECT o.user_id, MIN(o.created_at) AS first_at
    FROM orders o
    WHERE o.tenant_id = sqlc.arg(tenant_id)
    GROUP BY o.user_id
)
SELECT user_id, first_at FROM first_orders;
`)

	ok, err := checkFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("expected a tenant-scoped CTE admin query to pass")
	}
}

func TestCheckFileScopesCustomerRowsToTheStore(t *testing.T) {
	for name, tc := range map[string]struct {
		sql string
		ok  bool
	}{
		"orders of a customer":            {`SELECT id FROM orders WHERE user_id = $1;`, false},
		"orders of a customer in a store": {`SELECT id FROM orders WHERE user_id = sqlc.arg(user_id) AND tenant_id = sqlc.arg(tenant_id);`, true},
		"change by customer":              {`UPDATE notifications SET read_at = now() WHERE user_id = $1;`, false},
		"account data":                    {`SELECT id FROM addresses WHERE user_id = $1;`, true},
		"joined":                          {`SELECT p.id FROM products p JOIN favorites f ON f.product_id = p.id WHERE f.user_id = $1;`, false},
	} {
		t.Run(name, func(t *testing.T) {
			ok, err := checkFile(writeQueryFile(t, "orders.sql", "-- name: Q :many\n"+tc.sql+"\n"))
			if err != nil {
				t.Fatal(err)
			}
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
		})
	}
}
