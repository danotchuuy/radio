package catalog

import (
	"time"
)

// A release can be scheduled at most this far ahead.
const maxScheduleAhead = 366 * 24 * time.Hour

// future returns t when it is still ahead, else nil: a publish time that has
// passed is just "out".
func future(t *time.Time) *time.Time {
	if t == nil || !t.After(time.Now()) {
		return nil
	}
	u := t.UTC()
	return &u
}

// parsePublishAt reads a publish time: RFC 3339, in the future, within a year.
func parsePublishAt(s string) (*time.Time, error) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return nil, invalid("publishAt must be a date and time like 2027-03-14T18:00:00Z.")
	}
	now := time.Now()
	if !t.After(now) {
		return nil, invalid("Choose a time in the future to schedule the release.")
	}
	if t.After(now.Add(maxScheduleAhead)) {
		return nil, invalid("A release can be scheduled at most a year ahead.")
	}
	t = t.UTC().Truncate(time.Minute)
	return &t, nil
}
