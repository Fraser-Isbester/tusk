package health

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// ClassifyPlan words an error from planning a statement with EXPLAIN. Like
// Classify it reads SQLSTATE codes and error types, never message text, which
// Postgres translates and rewords. The errors here are about the statement
// and the connection tusk plans it on, not about tusk's polling: the same
// code can mean something else to a fetcher, so the two do not share a table.
//
// Errors with no code listed fall through to Classify.
func ClassifyPlan(err error) Problem {
	if err == nil {
		return Problem{}
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		if p, ok := classifyPlanCode(pgErr.Code); ok {
			return p
		}
	}
	return Classify(err)
}

func classifyPlanCode(code string) (Problem, bool) {
	switch code {
	case "42501": // insufficient_privilege
		return Problem{KindPermission, "permission denied: tusk's role may not read an object this statement uses. Planning needs the same SELECT privileges as running it; use a role that has them"}, true
	case "57014": // query_canceled, here by statement_timeout
		return Problem{KindTimeout, "timed out: planning took longer than the statement timeout and was canceled"}, true
	case "55P03": // lock_not_available, by lock_timeout
		return Problem{KindTimeout, "timed out waiting for a lock: planning needs a lock on a table that another session holds (lock_timeout). Look for the holder in the blocking view and try again"}, true
	case "42601": // syntax_error
		return Problem{KindSyntax, "syntax error: the text is not a complete, valid statement. It may be cut off, or not plain SQL (the client may have rewritten it)"}, true
	case "42P01", "42703", "42883", "3F000", "42704":
		// undefined_table, undefined_column, undefined_function,
		// invalid_schema_name, undefined_object
		return Problem{KindMissing, "an object this statement names was not found for tusk's role and search_path. The original session may have used another schema or role"}, true
	case "42P02": // undefined_parameter: a $n and no value to bind
		return Problem{KindParameter, "the statement refers to a parameter ($n) that plain EXPLAIN cannot supply"}, true
	case "42P18", "42P08", "42804", "22P02", "42725":
		// indeterminate_datatype, ambiguous_parameter, datatype_mismatch,
		// invalid_text_representation, ambiguous_function
		return Problem{KindParameter, "parameter types cannot be inferred from the statement alone, so it cannot be planned without the original values"}, true
	case "25006": // read_only_sql_transaction
		return Problem{KindReadOnly, "refused: planning is done in a read-only transaction and this tried to write"}, true
	case "0A000": // feature_not_supported
		return Problem{KindSyntax, "this kind of statement cannot be planned with EXPLAIN on this server"}, true
	}
	return Problem{}, false
}
