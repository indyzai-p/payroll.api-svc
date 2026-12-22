package workspace

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// maxBytes keeps a workspace below db-svc's gRPC message limit (4 MiB).
const maxBytes = 3 << 20

// ErrConflict means the workspace changed since the revision the caller read.
var ErrConflict = &Error{http.StatusConflict, "The workspace changed since you loaded it. Reload and try again."}

// Store keeps one encrypted workspace per tenant (table pay_workspace, installed by indyzai.db-svc,
// migrations/<engine>/payroll).
type Store interface {
	// Load returns the tenant's workspace, creating an empty one on first use.
	Load(ctx context.Context, tenant, user string) (*State, int64, error)
	// Save replaces the workspace if it is still at revision, and returns the new revision.
	Save(ctx context.Context, tenant, user string, revision int64, s *State) (int64, error)
}

// Engine is the database db-svc connects to.
type Engine string

// The supported engines.
const (
	MySQL    Engine = "mysql"
	Postgres Engine = "postgres"
	Oracle   Engine = "oracle"
)

// SQLStore is the database Store. The statements are portable; only the placeholders differ.
type SQLStore struct {
	DB     *sql.DB
	Keys   *Keyring
	Engine Engine
}

// Bind rewrites ? placeholders for the engine.
func (e Engine) Bind(query string) string {
	mark := map[Engine]string{Postgres: "$", Oracle: ":"}[e]
	if mark == "" {
		return query
	}
	parts := strings.Split(query, "?")
	var b strings.Builder
	for i, part := range parts {
		b.WriteString(part)
		if i < len(parts)-1 {
			b.WriteString(mark + strconv.Itoa(i+1))
		}
	}
	return b.String()
}

func (st *SQLStore) encode(s *State, tenant string, revision int64) (keyID string, nonce, sealed []byte, err error) {
	plain, err := json.Marshal(s)
	if err != nil {
		return "", nil, nil, err
	}
	if len(plain) > maxBytes {
		return "", nil, nil, &Error{http.StatusRequestEntityTooLarge, "The workspace is too large to save."}
	}
	keyID, nonce, sealed = st.Keys.seal(plain, tenant, revision)
	return keyID, nonce, sealed, nil
}

var errNoRow = errors.New("no workspace")

func (st *SQLStore) get(ctx context.Context, tenant string) (*State, int64, error) {
	var (
		schema          int
		revision        int64
		keyID           string
		nonce, envelope []byte
	)
	err := st.DB.QueryRowContext(ctx, st.Engine.Bind("SELECT schema_version, revision, key_id, nonce, payload FROM pay_workspace WHERE tenant_id = ?"), tenant).
		Scan(&schema, &revision, &keyID, &nonce, &envelope)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, errNoRow
	}
	if err != nil {
		return nil, 0, err
	}
	if schema != SchemaVersion {
		return nil, 0, fmt.Errorf("workspace schema version %d is not supported", schema)
	}
	plain, err := st.Keys.open(keyID, nonce, envelope, tenant, revision)
	if err != nil {
		return nil, 0, fmt.Errorf("decrypt workspace: %w", err)
	}
	s := &State{}
	if err := json.Unmarshal(plain, s); err != nil {
		return nil, 0, fmt.Errorf("decode workspace: %w", err)
	}
	s.normalize()
	return s, revision, nil
}

func (st *SQLStore) Load(ctx context.Context, tenant, user string) (*State, int64, error) {
	s, revision, err := st.get(ctx, tenant)
	if !errors.Is(err, errNoRow) {
		return s, revision, err
	}
	keyID, nonce, sealed, err := st.encode(Empty(time.Now()), tenant, 1)
	if err != nil {
		return nil, 0, err
	}
	_, insertErr := st.DB.ExecContext(ctx, st.Engine.Bind("INSERT INTO pay_workspace (tenant_id, schema_version, revision, key_id, nonce, payload, updated_by, updated_at)"+
		" VALUES (?, ?, 1, ?, ?, ?, ?, ?)"), tenant, SchemaVersion, keyID, nonce, sealed, user, time.Now().UTC())
	// A concurrent first load keeps whichever row was inserted first.
	s, revision, err = st.get(ctx, tenant)
	if errors.Is(err, errNoRow) && insertErr != nil {
		err = insertErr
	}
	return s, revision, err
}

func (st *SQLStore) Save(ctx context.Context, tenant, user string, revision int64, s *State) (int64, error) {
	next := revision + 1
	keyID, nonce, sealed, err := st.encode(s, tenant, next)
	if err != nil {
		return 0, err
	}
	res, err := st.DB.ExecContext(ctx, st.Engine.Bind("UPDATE pay_workspace SET revision = ?, key_id = ?, nonce = ?, payload = ?, updated_by = ?,"+
		" updated_at = ? WHERE tenant_id = ? AND revision = ?"), next, keyID, nonce, sealed, user, time.Now().UTC(), tenant, revision)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if n != 1 {
		return 0, ErrConflict
	}
	return next, nil
}
