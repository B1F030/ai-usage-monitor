-- name: GetOrgBySlug :one
SELECT id, slug, name, created_at
FROM orgs
WHERE slug = $1;

-- name: InsertReportingOrg :one
INSERT INTO orgs (slug, name) VALUES (sqlc.arg(slug), 'Employee reporting')
ON CONFLICT (slug) DO NOTHING
RETURNING id;

-- name: InsertReportingOrgSettings :exec
INSERT INTO org_settings (org_id) VALUES ($1);

-- name: GetOrgSettings :one
SELECT *
FROM org_settings
WHERE org_id = $1;
