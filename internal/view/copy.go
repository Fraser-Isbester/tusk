package view

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/render"
)

// CopyPayload is what a view offers the clipboard.
type CopyPayload struct {
	Text string
	// What names the text for the status message: "SQL", "row", "details".
	What string
}

// Copyable is implemented by the views and detail pages that know what the
// user most likely wants on the clipboard.
//
// With record false (the y key) that is the most useful single thing: the full,
// unformatted SQL of a query, statement or transaction; the selected row
// elsewhere. With record true (Y) it is the whole row or page as "Key: value"
// lines, with DSN-shaped passwords masked, meant for pasting into an incident
// channel. The error says why there is nothing to copy.
type Copyable interface {
	CopyPayload(record bool) (CopyPayload, error)
}

// ErrNothingSelected means the cursor is not on a row that has anything to copy.
var ErrNothingSelected = errors.New("nothing selected to copy")

// field is one "Key: value" line of a record. A multi-line value (SQL) goes
// on the lines below the key, indented.
type field struct{ key, value string }

// formatRecord renders fields as "Key: value" lines, skipping those whose
// value is empty.
func formatRecord(fields []field) string {
	var b strings.Builder
	for _, f := range fields {
		if f.value == "" {
			continue
		}
		if strings.Contains(f.value, "\n") {
			b.WriteString(f.key + ":\n")
			for _, line := range strings.Split(f.value, "\n") {
				b.WriteString("  " + line + "\n")
			}
			continue
		}
		b.WriteString(f.key + ": " + f.value + "\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// recordPayload is the Y payload: the record with passwords masked, because
// this text leaves the terminal for a shared channel. The y payloads are
// verbatim, so what is pasted into psql is what the database ran.
func recordPayload(fields []field) CopyPayload {
	return CopyPayload{Text: health.Redact(formatRecord(fields)), What: "details"}
}

func isoTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func durText(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	return render.FormatDuration(d)
}

// QueryFields is the record of an active query.
func queryFields(q client.Query) []field {
	fields := []field{
		{"PID", fmt.Sprintf("%d", q.PID)},
		{"User", q.User},
		{"Application", q.App},
		{"Database", q.Database},
		{"Client", q.ClientAddr},
		{"State", q.State},
	}
	if q.WaitEventType != "" || q.WaitEvent != "" {
		fields = append(fields, field{"Wait event", strings.Trim(q.WaitEventType+":"+q.WaitEvent, ":")})
	}
	fields = append(fields,
		field{"Duration", durText(q.Duration)},
		field{"Query start", isoTime(q.QueryStart)},
		field{"Backend start", isoTime(q.BackendStart)},
	)
	if q.BlockedBy > 0 {
		fields = append(fields, field{"Blocked by", fmt.Sprintf("PID %d", q.BlockedBy)})
	}
	if q.QueryID != 0 {
		fields = append(fields, field{"Query ID", fmt.Sprintf("%d", q.QueryID)})
	}
	fields = append(fields, commentFields(q.Comment, q.QueryText)...)
	return append(fields, field{"Query", q.QueryText})
}

// commentFields lists the SQLcommenter tags, from the session and from the
// statement text.
func commentFields(c client.SQLComment, text string) []field {
	m := mergeComments(text)
	pick := func(a, b string) string {
		if a != "" {
			return a
		}
		return b
	}
	return []field{
		{"Tag app", pick(m.App, c.App)},
		{"Tag route", pick(m.Route, c.Route)},
		{"Tag controller", pick(m.Controller, c.Controller)},
		{"Tag action", pick(m.Action, c.Action)},
		{"Tag framework", pick(m.Framework, c.Framework)},
	}
}

// QueryPayload is what y (SQL) and Y (record) copy for an active query. The
// SQL is the text pg_stat_activity holds, byte for byte: unformatted, not
// highlighted, not truncated for display.
func QueryPayload(q client.Query, record bool) (CopyPayload, error) {
	if record {
		return recordPayload(queryFields(q)), nil
	}
	if strings.TrimSpace(q.QueryText) == "" {
		return CopyPayload{}, errors.New("this session has no query text")
	}
	return CopyPayload{Text: q.QueryText, What: "SQL"}, nil
}

// TransactionPayload is what y and Y copy for a transaction: its current (or
// last) statement, or the transaction as a record.
func TransactionPayload(t client.Transaction, record bool) (CopyPayload, error) {
	if record {
		return recordPayload([]field{
			{"PID", fmt.Sprintf("%d", t.PID)},
			{"User", t.User},
			{"Application", t.App},
			{"Database", t.Database},
			{"Client", t.ClientAddr},
			{"State", t.State},
			{"Transaction age", durText(t.XactDuration)},
			{"Transaction start", isoTime(t.XactStart)},
			{"Last query age", durText(t.QueryDuration)},
			{"Backend start", isoTime(t.BackendStart)},
			{"Locks held", fmt.Sprintf("%d", t.LockCount)},
			{"Query", t.QueryText},
		}), nil
	}
	if strings.TrimSpace(t.QueryText) == "" {
		return CopyPayload{}, errors.New("this transaction has no query text")
	}
	return CopyPayload{Text: t.QueryText, What: "SQL"}, nil
}

// SlowQueryPayload is what y and Y copy for a pg_stat_statements row. The SQL
// is the normalized text the server keeps, with $1 placeholders.
func SlowQueryPayload(s client.SlowQuery, record bool) (CopyPayload, error) {
	if s.Restricted() {
		return CopyPayload{}, errors.New("the server hides this statement's text (needs pg_read_all_stats)")
	}
	if record {
		fields := []field{
			{"Database", s.Database},
			{"User", s.User},
		}
		if s.QueryID != 0 {
			fields = append(fields, field{"Query ID", fmt.Sprintf("%d", s.QueryID)})
		}
		fields = append(fields,
			field{"Calls", fmt.Sprintf("%d", s.Calls)},
			field{"Total time", render.FormatMillis(s.TotalTime)},
			field{"Mean time", render.FormatMillis(s.MeanTime)},
			field{"Rows", fmt.Sprintf("%d", s.Rows)},
		)
		if s.Calls > 0 {
			fields = append(fields, field{"Rows per call", fmt.Sprintf("%d", s.Rows/s.Calls)})
		}
		fields = append(fields,
			field{"Shared blocks hit", fmt.Sprintf("%d", s.SharedBlksHit)},
			field{"Shared blocks read", fmt.Sprintf("%d", s.SharedBlksRead)},
			field{"Shared blocks dirtied", fmt.Sprintf("%d", s.SharedBlksDirtied)},
			field{"Shared blocks written", fmt.Sprintf("%d", s.SharedBlksWritten)},
		)
		if s.SharedBlksHit+s.SharedBlksRead > 0 {
			fields = append(fields, field{"Hit ratio", fmt.Sprintf("%.1f%%", s.HitRatio()*100)})
		}
		return recordPayload(append(fields, field{"Query", s.Query})), nil
	}
	if strings.TrimSpace(s.Query) == "" {
		return CopyPayload{}, errors.New("this statement has no text")
	}
	return CopyPayload{Text: s.Query, What: "SQL"}, nil
}

// LockPayload is what y and Y copy for a lock: both sessions and their
// statements, as one record either way (there is no single statement that is
// the most useful one).
func LockPayload(l client.Lock) CopyPayload {
	return recordPayload([]field{
		{"Lock type", l.LockType},
		{"Mode", l.Mode},
		{"Relation", l.Relation},
		{"Wait time", durText(l.WaitDuration)},
		{"Blocked PID", fmt.Sprintf("%d", l.BlockedPID)},
		{"Blocked user", l.BlockedUser},
		{"Blocked application", l.BlockedApp},
		{"Blocked query", l.BlockedQuery},
		{"Blocking PID", fmt.Sprintf("%d", l.BlockingPID)},
		{"Blocking user", l.BlockingUser},
		{"Blocking application", l.BlockingApp},
		{"Blocking query", l.BlockingQuery},
	})
}

// TableRow is the generic payload for views without a better one: the row
// under the cursor as "Column: value" lines, with the column headers as keys.
// Both y and Y copy it; cell text is what the table shows, which for long
// values is already shortened. Values read as plain text: color and escape
// tags are removed.
func TableRow(t *tview.Table) (CopyPayload, error) {
	row, _ := t.GetSelection()
	if row < 1 || row >= t.GetRowCount() {
		return CopyPayload{}, ErrNothingSelected
	}
	var fields []field
	for c := 0; c < t.GetColumnCount(); c++ {
		cell := t.GetCell(row, c)
		if cell == nil {
			continue
		}
		key := ""
		if h := t.GetCell(0, c); h != nil {
			key = plainText(h.Text)
		}
		val := plainText(cell.Text)
		if key == "" {
			key = fmt.Sprintf("Column %d", c+1)
		}
		fields = append(fields, field{key, val})
	}
	// A message row ("No rows", a section title) has an unselectable first cell.
	if first := t.GetCell(row, 0); first == nil || first.NotSelectable {
		return CopyPayload{}, ErrNothingSelected
	}
	text := formatRecord(fields)
	if strings.TrimSpace(text) == "" {
		return CopyPayload{}, ErrNothingSelected
	}
	return CopyPayload{Text: health.Redact(text), What: "row"}, nil
}

// plainText is s as a person sees it in a table cell: style tags
// ("[red]", "[-]", "[:b]") are dropped and tview escapes undone, so "[[:]x]"
// reads "[x]".
func plainText(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '[' {
			if j := strings.IndexByte(s[i:], ']'); j > 0 && isStyleTag(s[i+1:i+j]) {
				i += j + 1
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return strings.TrimSpace(b.String())
}

// styleTagRe is tview's tag grammar for the text between [ and ]:
// foreground, background, attributes, then an optional URL. Anything else in
// brackets (an array index, "[0]") is literal text and stays.
var styleTagRe = regexp.MustCompile(`^(?:[a-zA-Z]+|#[0-9a-zA-Z]{6}|-)?(?::(?:[a-zA-Z]+|#[0-9a-zA-Z]{6}|-)?(?::(?:[lbidrus]+|-)?(?::[^\]]*)?)?)?$`)

func isStyleTag(s string) bool { return styleTagRe.MatchString(s) }

// CopyPayload implements Copyable: y copies the selected query's SQL, Y its
// record. A completed (grey) row has no live query to copy.
func (v *Queries) CopyPayload(record bool) (CopyPayload, error) {
	q, ok := v.SelectedQuery()
	if !ok {
		return CopyPayload{}, ErrNothingSelected
	}
	return QueryPayload(q, record)
}

// CopyPayload implements Copyable for the selected transaction.
func (v *Transactions) CopyPayload(record bool) (CopyPayload, error) {
	t, ok := v.SelectedTransaction()
	if !ok {
		return CopyPayload{}, ErrNothingSelected
	}
	return TransactionPayload(t, record)
}

// CopyPayload implements Copyable for the selected statement.
func (v *SlowQueries) CopyPayload(record bool) (CopyPayload, error) {
	q, ok := v.SelectedQuery()
	if !ok {
		return CopyPayload{}, ErrNothingSelected
	}
	return SlowQueryPayload(q, record)
}

// CopyPayload implements Copyable for a detail page.
func (d *DetailView) CopyPayload(record bool) (CopyPayload, error) {
	if d.copy == nil {
		return CopyPayload{}, errors.New("nothing to copy on this page")
	}
	return d.copy(record)
}
