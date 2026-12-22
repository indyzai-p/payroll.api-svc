# Payroll workspace API

Base path `/v1/payroll-workspace`. `GET /healthz` needs no authentication.

## Requests

- `Authorization: Bearer <auth access token>`, checked with auth's gRPC `ValidateSession`.
- `X-Tenant-Id: <organization id>`. The user must be a member; see **Access**.
- Writes need `If-Match: "<revision>"`: 428 without it, 409 when stale.

## Access

Auth decides it, per organization. The API reads it with the auth service's gRPC `OrgTreeService/GetOrgTree` and the user's own token, and
matches their employee record by sign-in email.

| Who | `access.role` | Sees | May run |
| --- | --- | --- | --- |
| Tenant role `ADMIN`, `SUPER_ADMIN`, `OWNER`, `TENANT_ADMIN`, `HR_ADMIN`, `PAYROLL_ADMIN`, `FINANCE_ADMIN` or `FINANCE_MANAGER` (`PAYROLL_WORKSPACE_ROLES` overrides) | `admin` | everything | every command |
| `org_admin` or `manager` on an org-tree unit | `hr` | that unit and below, and their own record | everything except tenant-wide commands (payroll advance/new, filings, settings, integrations, backup restore, reset) |
| any other member with an employee record | `employee` | their own record | `profile/save` (not the email), `tax/save`, `request/{submit,cancel}` (not salary changes), `support/reply`, `notifications/read` |
| any other member | none | 403 | |

`member` and `viewer` grants add nothing. After a command, the service checks what actually changed against the
caller's scope before saving.

The org tree appears in the workspace as `organization.units`: one root for the organization and a business unit
per node, with the node's id. A node's country is taken from its code (`IN`, `US`, `GB`, `DE`, or for example
`US-WEST`), else from its parent, else `IN`; a unit with employees keeps its country. Administrators assign
employees to units by editing them. With an empty tree the workspace keeps its own units.

## Responses

`{schemaVersion, tenantId, revision, simulation: true, data, state, access: {role, employeeId, unitIds}}` with
`ETag: "<revision>"`; `state` is the part of the workspace the caller may see. Errors are `{"detail": "..."}`.
`GET tenants` returns `{items: [{id, name}]}`, the organizations the user belongs to.

## Endpoints

| Reads (GET) | |
| --- | --- |
| `workspace`, `backup`, `catalog` | whole workspace; `catalog` lists every path |
| `employees`, `employees/{id}`, `organization`, `organization/hierarchy` | filters `q`, `dept`, `status`, `branchId`, `businessUnitId` |
| `requests`, `requests/{id}` | filters `employeeId`, `kind`, `status` |
| `payroll/current`, `payroll/runs`, `reports/payroll`, `payslips` | `currency`, `dept`, `branchId`, `employeeId`, `month` |
| `profile`, `tax/declarations`, `leave/balances` | `employeeId` (default: the first employee) |
| `pos/branches`, `pos/shifts`, `filings`, `settings`, `integrations`, `notifications`, `audit` | |

Collections take `limit` (1–1000, default 100) and `offset`, and return `{items, total, limit, offset}`.

Commands (POST): `employee/{save,bulk,exit,onboard}`, `payroll/{adjust,advance,new}`, `request/{submit,decide,cancel}`,
`support/reply`, `profile/save`, `tax/save`, `filing/{submit,state}`, `settings/save`, `integration/{toggle,sync}`,
`notifications/read`, `backup/restore`, `workspace/reset`, `pos/branch/save`, `pos/employee/assign`,
`pos/shifts/{import,approve,remove}`. Payloads and rules are those of the UI's
[payroll-workspace-api.md](../../payroll.payroll-ui/docs/payroll-workspace-api.md).

## Storage

Table `pay_workspace`, one row per organization, installed by db-svc (`migrations/<engine>/payroll`). The payload is
encrypted with AES-256-GCM before it leaves the service, bound to the organization and revision. A workspace is
limited to 3 MiB.

## Configuration

| Variable | |
| --- | --- |
| `PAYROLL_DB` | `mysql` (default), `postgres` or `oracle` |
| `DBSVC_ADDR`, `DBSVC_TOKEN`, `DBSVC_MODULE` | the db-svc server of that database (`db-<PAYROLL_DB>-svc:9090`, module `payroll`) |
| `AUTH_GRPC_ADDR` | `auth-api:30051`, for sessions and the organization tree |
| `PAYROLL_ENCRYPTION_KEYS`, `PAYROLL_ENCRYPTION_ACTIVE_KEY_ID` | JSON `{"id": "<base64 32 bytes>"}`; keep old keys while rows use them |
| `PAYROLL_WORKSPACE_ROLES`, `CORS_ORIGINS`, `HTTP_ADDR` | |

The service speaks plain HTTP: put TLS in front of it (the gateway does). The UI refuses non-HTTPS URLs.
