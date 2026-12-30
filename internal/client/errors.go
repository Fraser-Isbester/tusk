package client

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// ExtensionError reports that a query needs an extension the server does not
// have installed or loaded. It satisfies health.ExtensionError, which is how
// the TUI words it, without this package importing that one.
type ExtensionError struct {
	Name string
	Err  error
}

func (e *ExtensionError) Error() string {
	return e.Name + " is not installed or not loaded: " + e.Err.Error()
}

// Unwrap exposes the underlying cause (a *pgconn.PgError, or pgx.ErrNoRows).
func (e *ExtensionError) Unwrap() error { return e.Err }

// Extension is the extension's name.
func (e *ExtensionError) Extension() string { return e.Name }

// wrapMissingExtension turns the errors a missing extension produces into an
// *ExtensionError and passes every other error through. It matches SQLSTATE
// codes, never message text: 42P01 (undefined_table) when the view does not
// exist, 55000 (object_not_in_prerequisite_state) when the extension is
// created but its library is not in shared_preload_libraries.
func wrapMissingExtension(name string, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "55000") {
		return &ExtensionError{Name: name, Err: err}
	}
	return err
}

// isUndefinedColumn reports SQLSTATE undefined_column (42703).
func isUndefinedColumn(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42703"
}
