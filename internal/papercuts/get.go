package papercuts

import (
	"context"
	"errors"
	"slices"
	"strconv"
)

// papercuts_get limits (docs/design/mvp.md § 8.3).
const (
	// MaxGetIDs is the most ids one get accepts.
	MaxGetIDs = 20
	// DefaultAddendumLimit is the addendum_limit of a get that omits it.
	DefaultAddendumLimit = 20
	// MaxAddendumLimitOne caps addendum_limit when a get names one id.
	MaxAddendumLimitOne = 200
	// MaxAddendumLimitMany caps addendum_limit when a get names several ids.
	MaxAddendumLimitMany = 50
)

// CommitPattern is the regular expression, in a syntax both Go and
// PostgreSQL accept, that a context's commit must match to be a recorded
// commit (docs/design/mvp.md § 4.3). Agents pass the recorded commit to git,
// so a value that could be read as an option or a shell expression is never
// returned.
const CommitPattern = `^[0-9a-f]{7,40}$`

// ErrAddendumNotOwned is returned by Store.Get when GetQuery.AddendumBefore
// does not name an addendum of the requested papercut.
var ErrAddendumNotOwned = errors.New("addendum_before does not name an addendum of the requested papercut")

// GetInput is a papercuts_get call. Every optional field is a pointer (or
// nil), so an omitted value is distinguishable from a zero one.
type GetInput struct {
	IDs []int64
	// AddendumLimit is the most addendums returned per papercut, newest
	// first; nil means DefaultAddendumLimit.
	AddendumLimit *int
	// AddendumKinds restricts the addendums returned; empty means every
	// kind.
	AddendumKinds []string
	// AddendumBefore returns only addendums with a smaller id. It is
	// allowed only with one id, and must name an addendum of that papercut.
	AddendumBefore *int64
}

// GetQuery is a validated get, as the service hands it to the store.
type GetQuery struct {
	// IDs holds 1 to MaxGetIDs ids, without repeats.
	IDs []int64
	// AddendumLimit is the most addendums returned per papercut, newest
	// first by id; 0 returns none.
	AddendumLimit int
	// AddendumKinds restricts the addendums returned; nil returns every
	// kind. It does not restrict Record.AddendumCounts.
	AddendumKinds []AddendumKind
	// AddendumBefore, when set, returns only addendums with a smaller id.
	// IDs then holds one id, and AddendumBefore must name one of that
	// papercut's addendums, or Get returns ErrAddendumNotOwned.
	AddendumBefore *int64
}

// GetResult is the outcome of Get.
type GetResult struct {
	// Records are the papercuts found, in the order their ids were first
	// requested.
	Records []Record
	// NotFound lists the requested ids that name no papercut, or is nil.
	NotFound []int64
}

// Get reads 1 to MaxGetIDs papercuts by id, each with its metadata,
// projection values, duplicate root, a page of its addendums newest first
// (docs/design/mvp.md § 4.2), its addendum counts per kind, and its recorded
// versions and commits (§ 4.3).
//
// Missing ids are returned in NotFound; only a get in which no id exists
// fails, with a *NotFoundError naming them. Bad parameters return a
// *ValidationError before any database call.
func (s *Service) Get(ctx context.Context, in GetInput) (GetResult, error) {
	q, err := planGet(in)
	if err != nil {
		return GetResult{}, err
	}
	found, missing, err := s.store.Get(ctx, q)
	if errors.Is(err, ErrAddendumNotOwned) {
		return GetResult{}, &ValidationError{
			Field: "addendum_before", Rule: RuleConflict,
			Detail: "addendum_before: addendum " + itoa(*q.AddendumBefore) + " is not an addendum of papercut " +
				itoa(q.IDs[0]) + "; pass the id of the oldest addendum a previous papercuts_get returned for it",
		}
	}
	if err != nil {
		return GetResult{}, err
	}
	if len(found) == 0 {
		return GetResult{}, &NotFoundError{Field: "ids", IDs: missing}
	}
	return GetResult{Records: found, NotFound: missing}, nil
}

// planGet checks a get's parameters (docs/design/mvp.md § 8.3) and returns
// its query. It is pure, so a rejected get makes no database call.
func planGet(in GetInput) (GetQuery, error) {
	if n := len(in.IDs); n < 1 || n > MaxGetIDs {
		return GetQuery{}, &ValidationError{
			Field: "ids", Rule: RuleRange, Limit: "1 to " + strconv.Itoa(MaxGetIDs) + " ids",
			Detail: "got " + strconv.Itoa(n),
		}
	}
	// A repeated id names one papercut: it counts once toward the
	// addendum_limit cap and the one-id rule of addendum_before.
	q := GetQuery{IDs: uniqueIDs(in.IDs), AddendumLimit: DefaultAddendumLimit, AddendumBefore: in.AddendumBefore}
	distinct := len(q.IDs)

	if in.AddendumLimit != nil {
		limit, maxLimit := "0 to "+strconv.Itoa(MaxAddendumLimitOne)+" with one id", MaxAddendumLimitOne
		if distinct > 1 {
			limit, maxLimit = "0 to "+strconv.Itoa(MaxAddendumLimitMany)+" with several ids (0 to "+
				strconv.Itoa(MaxAddendumLimitOne)+" with one id)", MaxAddendumLimitMany
		}
		if n := *in.AddendumLimit; n < 0 || n > maxLimit {
			return GetQuery{}, &ValidationError{
				Field: "addendum_limit", Rule: RuleRange, Limit: limit, Detail: "got " + strconv.Itoa(n),
			}
		}
		q.AddendumLimit = *in.AddendumLimit
	}

	for _, k := range in.AddendumKinds {
		v, err := parseEnum("addendum_kinds", k, AddendumKinds)
		if err != nil {
			return GetQuery{}, err
		}
		if !slices.Contains(q.AddendumKinds, v) {
			q.AddendumKinds = append(q.AddendumKinds, v)
		}
	}

	if in.AddendumBefore != nil && distinct > 1 {
		return GetQuery{}, conflict("addendum_before", "addendum_before pages one papercut's addendums, so it "+
			"applies only when ids holds one id; got "+strconv.Itoa(distinct)+" ids. Get that papercut on its own")
	}
	return q, nil
}

// uniqueIDs returns ids without repeats, in first-seen order.
func uniqueIDs(ids []int64) []int64 {
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}
