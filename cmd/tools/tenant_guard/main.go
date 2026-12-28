package main

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// tenantGuard scans the SQL query files. In admin_*.sql a SELECT/UPDATE/DELETE on
// a tenant-bearing table must contain a tenant_id filter. In every other file a
// statement that selects a customer's rows (user_id = ...) from such a table must
// contain one too: a customer can shop in several stores.
// Exit code 0 = ok, 1 = violation, 2 = other error.
func main() {
	root := "internal/db/queries"
	deny, err := scan(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tenant_guard error: %v\n", err)
		os.Exit(2)
	}
	if len(deny) > 0 {
		for _, v := range deny {
			fmt.Fprintf(os.Stderr, "VIOLATION: %s\n", v)
		}
		os.Exit(1)
	}
	fmt.Println("tenant_guard: OK")
}

// Tables that DON'T require tenant_id in queries (no tenant_id column, or implicitly scoped)
var exemptTables = map[string]bool{
	// Global reference tables (no tenant_id column)
	"brands":          true,
	"categories":      true,
	"users":           true,
	"audit_logs":      true,
	"password_resets": true,
	"sessions":        true,
	"domain_events":   true, // filtered by topic/aggregate_id
	"webhook_dlq":     true, // scoped by delivery
	// Implicitly tenant-scoped via cart_id (cart has tenant_id)
	"cart_items": true,
	// Implicitly tenant-scoped via user_id (users -> tenant mapping exists)
	"addresses": true,
	// Webhook tables (scoped by endpoint which has tenant_id)
	"webhook_endpoints":  true,
	"webhook_deliveries": true,
	// Tables with globally unique UUID primary keys - implicitly tenant-scoped
	// These use globally unique UUID PKs; tenant isolation is enforced at app layer
	"carts":             true,
	"orders":            true,
	"payments":          true,
	"shipments":         true,
	"notifications":     true,
	"reviews":           true,
	"favorites":         true,
	"vouchers":          true,
	"voucher_rules":     true,
	"orders_status":     true,
	"orders_settlement": true,
}

// Tables that MUST have tenant_id in admin SELECT/UPDATE/DELETE queries. The
// remaining query files include system jobs and parent-key-scoped operations that
// need a more complete SQL parser and table inventory before all of them can be
// checked safely; there only the reads and writes of a customer's rows are.
var requiresTenantIDTables = map[string]bool{
	"brands":     true,
	"categories": true,
	"carts":      true,
	"orders":     true,
	"products":   true,
	"vouchers":   true,
	// Staff RBAC: tenant roles are authorization data and must never be read
	// or written across tenants.
	"tenant_memberships": true,
}

// customerTables hold rows of a customer in one store.
var customerTables = map[string]bool{
	"carts": true, "favorites": true, "notifications": true, "orders": true, "payments": true,
	"product_alert_subscriptions": true, "product_questions": true, "refunds": true, "returns": true,
	"reviews": true, "shipments": true, "support_tickets": true, "tenant_memberships": true,
	"user_product_views": true, "user_recommendation_cache": true,
}

// accountQueryFiles export and delete a whole account, which is one person in all
// stores. The access matrix (internal/app/access_matrix_test.go) checks who may do it.
var accountQueryFiles = map[string]bool{"privacy.sql": true}

var (
	reUserFilter = regexp.MustCompile(`(?i)\b(?:\w+\.)?user_id\s*=`)
	// reSelect also matches statements that open with a CTE (WITH ... SELECT),
	// otherwise every CTE-based admin read would skip the check entirely.
	reSelect   = regexp.MustCompile(`(?i)^\s*(?:with|select)\b`)
	reUpdate   = regexp.MustCompile(`(?i)^\s*update\b`)
	reDelete   = regexp.MustCompile(`(?i)^\s*delete\b`)
	reTenant   = regexp.MustCompile(`(?i)\b(?:\w+\.)?tenant_id\s*=\s*(?:\$[0-9]+|sqlc\.(?:n?arg)\([^)]*\)|(?:\w+\.)?tenant_id|\w+)`)
	reTableRef = regexp.MustCompile(`(?i)\b(from|update|delete\s+from|join)\s+(\w+)`)
)

func scan(dir string) ([]string, error) {
	var violations []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if filepath.Ext(path) != ".sql" {
			return nil
		}
		ok, err := checkFile(path)
		if err != nil {
			return err
		}
		if !ok {
			violations = append(violations, path)
		}
		return nil
	})
	return violations, err
}

func checkFile(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()

	contents, err := io.ReadAll(f)
	if err != nil {
		return false, err
	}
	if accountQueryFiles[filepath.Base(path)] {
		return true, nil
	}
	admin := isAdminQueryFile(path)

	violations := 0
	for _, rawStatement := range strings.Split(string(contents), ";") {
		statement := stripSQLComments(rawStatement)
		if statement == "" {
			continue
		}
		if reSelect.MatchString(statement) || reUpdate.MatchString(statement) || reDelete.MatchString(statement) {
			// Check if this query references a table that requires tenant_id
			needed := requiresTenantID(statement)
			if !admin {
				needed = reUserFilter.MatchString(statement) && referencesAny(statement, customerTables)
			}
			if needed && !hasTenantID(statement) {
				violations++
			}
		}
	}
	return violations == 0, nil
}

func isAdminQueryFile(path string) bool {
	return strings.HasPrefix(strings.ToLower(filepath.Base(path)), "admin_")
}

// stripSQLComments removes line comments before statement matching. Query
// files use comments for sqlc names and documentation; removing them lets a
// query start on any line without weakening the statement boundary check.
func stripSQLComments(sql string) string {
	var b strings.Builder
	for _, line := range strings.Split(sql, "\n") {
		if idx := strings.Index(line, "--"); idx >= 0 {
			line = line[:idx]
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}

// requiresTenantID checks if the query references a table that requires tenant_id filtering
func requiresTenantID(query string) bool {
	matches := reTableRef.FindAllStringSubmatch(query, -1)
	for _, m := range matches {
		if len(m) >= 3 {
			table := strings.ToLower(m[2])
			// Check if this table requires tenant_id
			if requiresTenantIDTables[table] {
				return true
			}
			// Skip tables that are globally scoped or reached through a
			// tenant-bearing parent key.
			if exemptTables[table] {
				continue
			}
		}
	}
	return false
}

func referencesAny(query string, tables map[string]bool) bool {
	for _, m := range reTableRef.FindAllStringSubmatch(query, -1) {
		if tables[strings.ToLower(m[2])] {
			return true
		}
	}
	return false
}

// hasTenantID accepts a statement on the first `tenant_id = ...` match. It does
// not verify that every table reference (each CTE, subquery or join) carries
// its own filter; that needs a real SQL parser. The Postgres integration tests
// (for example internal/admin/reports_integration_test.go) are the proof of
// isolation, this guard is a lint.
func hasTenantID(query string) bool {
	return reTenant.MatchString(query)
}
