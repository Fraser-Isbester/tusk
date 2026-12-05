package audit

import "time"

// SetNow injects the clock used to rate-limit failure logs.
func (s *JSONSink) SetNow(f func() time.Time) { s.now = f }
