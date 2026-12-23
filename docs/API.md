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
| any other member with an employee record | `employee` | their own record | `profile/save` (not the email), `tax/save`, `tax/regime`, `request/{submit,cancel}` (not salary changes), `support/reply`, `notifications/read` |
| any other member | none | 403 | |

Only administrators see other people's PAN and bank account. Everyone else gets them masked to the last four
characters; saving an employee with the masked value keeps the stored one. Without an administrator role nobody
may change their own salary, status, payment inputs or attendance, or decide their own requests. Personal reads
and commands with no `employeeId` act on the signed-in employee.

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
| `profile`, `tax/declarations`, `leave/balances` | `employeeId` (default: your own record; the first employee for an administrator without one) |
| `pos/branches`, `pos/shifts`, `filings`, `settings`, `integrations`, `notifications`, `audit` | |

Collections take `limit` (1–1000, default 100) and `offset`, and return `{items, total, limit, offset}`.

Commands (POST): `employee/{save,bulk,exit,onboard}`, `payroll/{adjust,advance,new}`, `request/{submit,decide,cancel}`,
`support/reply`, `profile/save`, `tax/{save,regime}`, `loan/save`, `rules/{save,reset}`, `filing/{submit,state}`, `settings/save`, `integration/{toggle,sync}`,
`notifications/read`, `backup/restore`, `workspace/reset`, `pos/branch/save`, `pos/employee/assign`,
`pos/shifts/{import,approve,remove}`. Payloads and rules are those of the UI's
[payroll-workspace-api.md](../../payroll.payroll-ui/docs/payroll-workspace-api.md).

## Country rules and the worker

Default rules are rows of `pay_rules`, one for each country and `effective_from` date, seeded by db-svc and
required at start; the service rereads them every minute. A tax-code change adds a row and keeps the earlier ones. Administrators may replace a country's rules for their organization (`rules/save`, `rules/reset`). Each
approval level of a request needs a different person unless that person is an administrator.

With `PAYROLL_ASYNC=true` (set in `compose.yaml`) a disbursement is stored as `run.queued`, and
`payroll-api-svc worker` (the `payroll-worker` container) completes it. See the UI's
[payroll-workspace-api.md](../../payroll.payroll-ui/docs/payroll-workspace-api.md#pay-calculation-and-country-rules).

## Events from POS

The worker consumes `payroll-events`, bound to the direct exchange `hr.events` (vhost `pos`, broker user
`payroll`). Message: `{eventId, type, version, tenantId, data}`; `data` identifies the person by `email` or
`posStaffId`, with `by` naming who entered it. pos.api-svc (`internal/platform/hrevents`) publishes it.

| Type | `data` | Effect |
| --- | --- | --- |
| `employee.created` | `name, email, role, dept, ctc, currency, state, joined` | Adds the employee without PAN or bank; HR adds them before disbursement |
| `attendance.recorded` | `shiftId, branchName, openedAt, closedAt` | A shift: 8 hours a day, the rest overtime. Approved automatically up to 12 hours a day, unless the person entered it themselves. Overlapping time counts once. Dated in `PAYROLL_TIMEZONE` |
| `leave.recorded` | `leaveType, from, to, reason` | Approved leave; `Unpaid` is loss of pay |
| `pay.recorded` | `kind, amount, date` | Added to the open payroll's bonus, commission, arrears, overtime or deduction |

Each event applies once. One that cannot apply yet (unknown employee, locked payroll, later month) waits in
the workspace and is retried when it changes; one that never can is kept as rejected. Administrators see both
in `state.inbox`. Messages that are not events go to `payroll-events.failed`. Anyone who can publish to
`hr.events` can add employees and pay, so protect the POS broker credentials.

## Storage

Table `pay_workspace`, one row per organization, installed by db-svc (`migrations/<engine>/payroll`). The payload is
encrypted with AES-256-GCM before it leaves the service, bound to the organization and revision. A workspace is
limited to 3 MiB.

## Configuration

| Variable | |
| --- | --- |
| `PAYROLL_DB` | `mysql` (default), `postgres` or `oracle` |
| `DBSVC_ADDR`, `DBSVC_TOKEN`, `DBSVC_MODULE` | the db-svc server of that database (`db-<PAYROLL_DB>-svc:9090`, module `payroll`) |
| `PAYROLL_ASYNC` | `true` leaves disbursements to the worker |
| `AUTH_GRPC_ADDR` | `auth-api:30051`, for sessions and the organization tree |
| `PAYROLL_ENCRYPTION_KEYS`, `PAYROLL_ENCRYPTION_ACTIVE_KEY_ID` | JSON `{"id": "<base64 32 bytes>"}`; keep old keys while rows use them |
| `PAYROLL_WORKSPACE_ROLES`, `CORS_ORIGINS`, `HTTP_ADDR` | |

The service speaks plain HTTP: put TLS in front of it (the gateway does). The UI refuses non-HTTPS URLs.

## POS operations

POS features are on only for organizations that have the POS app: the auth service lists it (`GET /api/v2/tenants/{tenant}/applications`, `pos` active). The response `access.pos` says so, and `pos.*` commands are refused otherwise.

`POST pos/sync` reads the payroll month's stores and closed counter sessions from the POS API (`GET /api/v1/hr/operations?month=YYYY-MM`, managers only) with the caller's own token. Sessions are applied like published attendance events, so none counts twice. Settings: `AUTH_HTTP_URL`, `POS_API_URL`.
