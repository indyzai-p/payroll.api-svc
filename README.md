# payroll.api-svc

Payroll API service (Go), the backend of [payroll.payroll-ui](../payroll.payroll-ui). It stores one workspace per
auth organization in MySQL, PostgreSQL or Oracle, through [indyzai.db-svc](../../indyzai.db-svc). Users sign in with auth-service, and its
organization tree decides what each of them sees ([access](docs/API.md#access)).

Payroll figures, payments, government filings and integrations are **simulations**, and a new organization
starts empty (`make payroll-seed` in indyzai.infra adds test employees locally).

```sh
make up                       # shared stack + db-svc (MySQL) + this service
make up PAYROLL_DB=postgres   # or oracle
make test
```

- API: http://localhost:9402 (this machine only), https://api.indyzai.local/payroll through the gateway
- Endpoints, authentication and configuration: [docs/API.md](docs/API.md)
