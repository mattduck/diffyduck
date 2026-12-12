package ticketcli

import (
	"fmt"
	"strings"
	"time"

	"github.com/mattduck/diffyduck/pkg/ticketdb"
)

// ticketFilter is the set of `tdb list` filters that apply to db entries. The
// plain db listing (runStateList) and the merged/JSON listing (gatherTickets)
// both use it, so a flag can't be honoured by one path and ignored by the
// other. Branch scoping is resolved by each caller, since they warn and fail
// differently, and passed in as branch ("" = every branch).
type ticketFilter struct {
	o      ListOptions
	status string
	cutoff time.Time // zero = no --since filter
}

// newTicketFilter validates the options the filter needs. An invalid --since is
// an error rather than a silently absent filter.
func newTicketFilter(o ListOptions, now time.Time) (*ticketFilter, error) {
	f := &ticketFilter{o: o, status: o.Status}
	if f.status == "" {
		f.status = "unresolved"
	}
	if o.Since != "" {
		dur, err := parseSinceDuration(o.Since)
		if err != nil {
			return nil, fmt.Errorf("invalid --since value: %w", err)
		}
		if dur > 0 {
			f.cutoff = now.Add(-dur)
		}
	}
	return f, nil
}

// keep reports whether c passes every filter, with branch the resolved branch
// scope ("" for all branches).
func (f *ticketFilter) keep(c *ticketdb.Comment, branch string) bool {
	o := f.o
	if branch != "" && c.Branch != branch {
		return false
	}
	switch f.status {
	case "resolved":
		if !c.Resolved {
			return false
		}
	case "unresolved":
		if c.Resolved {
			return false
		}
	}
	switch o.Kind {
	case "comment":
		if c.IsStandalone() {
			return false
		}
	case "issue":
		if !c.IsStandalone() {
			return false
		}
	}
	if !f.cutoff.IsZero() && !c.Created.After(f.cutoff) {
		return false
	}
	if o.AuthorSet {
		if o.Author == "" {
			if c.Author != "" {
				return false
			}
		} else if !strings.Contains(strings.ToLower(c.Author), strings.ToLower(o.Author)) {
			return false
		}
	}
	if !fileMatches(o.File, c.File) {
		return false
	}
	if !grepMatches(o.Grep, c.Text, c.Title) {
		return false
	}
	if o.Scope != "" && !strings.EqualFold(o.Scope, c.Scope) {
		return false
	}
	if o.Type != "" && !strings.EqualFold(o.Type, c.Type) {
		return false
	}
	if o.Ticket != "" && !strings.EqualFold(o.Ticket, c.Ticket) {
		return false
	}
	if len(o.Prefixes) > 0 && !prefixMatches(o.Prefixes, c.Prefix) {
		return false
	}
	if len(o.ExcludePrefixes) > 0 && prefixMatches(o.ExcludePrefixes, c.Prefix) {
		return false
	}
	return true
}
