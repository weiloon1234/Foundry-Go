package telemetry

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"slices"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/telemetry/internal/store"
	"github.com/weiloon1234/Foundry-Go/temporal"
)

// existingKeys tells which keys are stored. When one of them is new, it also returns the
// number of stored rows for the limit. That count reads the whole table under the storage
// lock, so a flush without a new key does without it.
func existingKeys[M any, K comparable](ctx context.Context, tx *database.Tx, table orm.Table[M, K], keys []K) (map[K]bool, int64, error) {
	result := make(map[K]bool, len(keys))
	for chunk := range slices.Chunk(keys, orm.MaxMembershipValues) {
		selected, err := rows.Read(rows.SelectValue(table.Query().Where(orm.In(table.Key(), chunk...)), table.Key())).All(ctx, tx)
		if err != nil {
			return nil, 0, err
		}
		for _, key := range selected {
			result[key] = true
		}
	}
	if !slices.ContainsFunc(keys, func(key K) bool { return !result[key] }) {
		return result, 0, nil
	}
	count, err := orm.Count(ctx, tx, table.Query())
	return result, count, err
}

func (s *storage) writeMetrics(ctx context.Context, tx *database.Tx, b batch) (uint64, error) {
	if len(b.buckets) == 0 {
		return 0, nil
	}
	keys := make([]store.MetricKey, len(b.buckets))
	for i, entry := range b.buckets {
		keys[i] = store.MetricKey(entry.Key)
	}
	existing, count, err := existingKeys(ctx, tx, metrics.Table, keys)
	if err != nil {
		return 0, err
	}
	var dropped uint64
	drafts := make([][]orm.Assignment[metricRow], 0, len(b.buckets))
	for _, entry := range b.buckets {
		key := store.MetricKey(entry.Key)
		if !existing[key] {
			if count >= int64(s.config.Retention.MaxMetricRows) {
				dropped = saturatingAdd(dropped, entry.Metric.Count)
				continue
			}
			count++
			existing[key] = true
		}
		at, err := temporal.NewDateTime(entry.At)
		if err != nil {
			return 0, err
		}
		m := entry.Metric
		hist, err := encodePayload(store.Histogram{Count: m.Count, Seconds: m.Seconds, Buckets: m.Buckets}, maxHistogramPayloadBytes)
		if err != nil {
			return 0, err
		}
		drafts = append(drafts, []orm.Assignment[metricRow]{orm.Set(metrics.Key(), key), orm.Set(metrics.RunID, s.runKey()), orm.Set(metrics.BucketAt, at), orm.Set(metrics.IntervalSeconds, int(entry.Interval/time.Second)), orm.Set(metrics.Route, m.Route), orm.Set(metrics.RoutePath, entry.Path), orm.Set(metrics.Method, m.Method), orm.Set(metrics.Status, m.Result.Status), orm.Set(metrics.Outcome, m.Result.Outcome), orm.Set(metrics.Histogram, hist)})
	}
	conflict := orm.OnConflict(orm.ConflictKey(metrics.Key())).DoUpdate(orm.ConflictIncoming(metrics.Histogram))
	for len(drafts) > 0 {
		n := min(len(drafts), orm.MaxInsertRows)
		if _, err := orm.UpsertMany(ctx, tx, metrics.Query(), conflict, drafts[:n]); err != nil {
			return 0, err
		}
		drafts = drafts[n:]
	}
	return dropped, nil
}

type orderedIssue struct {
	issue observedIssue
	index int
}

func (s *storage) writeIssues(ctx context.Context, tx *database.Tx, b batch) (uint64, error) {
	if len(b.issues) == 0 {
		return 0, nil
	}
	eventCount, err := orm.Count(ctx, tx, events.Query())
	if err != nil {
		return 0, err
	}
	keys := make([]Fingerprint, len(b.issues))
	ordered := make([]orderedIssue, len(b.issues))
	for i, issue := range b.issues {
		keys[i] = fingerprint(issue)
		ordered[i] = orderedIssue{issue: issue, index: i}
	}
	existing, issueCount, err := existingKeys(ctx, tx, issues.Table, keys)
	if err != nil {
		return 0, err
	}
	slices.SortStableFunc(ordered, func(a, b orderedIssue) int { return a.issue.At.UTC().Compare(b.issue.At.UTC()) })
	groups := make(map[Fingerprint]issueRow)
	eventDrafts := make([][]orm.Assignment[eventRow], 0, len(ordered))
	var dropped uint64
	for _, entry := range ordered {
		issue := entry.issue
		key := fingerprint(issue)
		if !existing[key] {
			if issueCount >= int64(s.config.Retention.MaxIssueRows) {
				dropped = saturatingAdd(dropped, 1)
				continue
			}
			issueCount++
			existing[key] = true
		}
		detail, err := encodePayload(issue.Detail, maxDetailPayloadBytes)
		if err != nil {
			return 0, err
		}
		group, known := groups[key]
		if !known {
			group = issueRow{Fingerprint: key, Source: issue.Source, Code: issue.Code, Route: issue.Route, Release: issue.Release, FirstAt: issue.At, LastAt: issue.At, Detail: detail}
		}
		group.Count++
		if issue.At.UTC().Before(group.FirstAt.UTC()) {
			group.FirstAt = issue.At
		}
		if issue.At.UTC().After(group.LastAt.UTC()) {
			group.LastAt = issue.At
			group.Detail = detail
		}
		groups[key] = group
		if eventCount >= int64(s.config.Retention.MaxEventRows) {
			dropped = saturatingAdd(dropped, 1)
			continue
		}
		eventCount++
		eventDrafts = append(eventDrafts, []orm.Assignment[eventRow]{orm.Set(events.Key(), eventID(b.id, entry.index)), orm.Set(events.Fingerprint, key), orm.Set(events.Source, issue.Source), orm.Set(events.CreatedAt, issue.At), orm.Set(events.Detail, detail)})
	}
	for len(eventDrafts) > 0 {
		n := min(len(eventDrafts), orm.MaxInsertRows)
		if _, err := orm.InsertMany(ctx, tx, events.Table, eventDrafts[:n]); err != nil {
			return 0, err
		}
		eventDrafts = eventDrafts[n:]
	}
	q := issues.Query()
	cr := rows.ConflictRowsOf(q)
	storedCount, proposedCount := expr.At(cr.Stored(), issues.Count), expr.At(cr.Proposed(), issues.Count)
	storedFirst, proposedFirst := expr.At(cr.Stored(), issues.FirstAt), expr.At(cr.Proposed(), issues.FirstAt)
	storedLast, proposedLast := expr.At(cr.Stored(), issues.LastAt), expr.At(cr.Proposed(), issues.LastAt)
	storedDetail, proposedDetail := expr.At(cr.Stored(), issues.Detail), expr.At(cr.Proposed(), issues.Detail)
	newer := expr.Greater(proposedLast, storedLast)
	conflict := orm.OnConflict(orm.ConflictKey(issues.Key())).DoUpdate(rows.SetConflictValue(issues.Count, expr.Add(storedCount, proposedCount)), rows.SetConflictValue(issues.FirstAt, expr.When(expr.Less(proposedFirst, storedFirst), proposedFirst).Else(storedFirst)), rows.SetConflictValue(issues.LastAt, expr.When(newer, proposedLast).Else(storedLast)), rows.SetConflictValue(issues.Detail, expr.When(newer, proposedDetail).Else(storedDetail)))
	keys = keys[:0]
	for key := range groups {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	drafts := make([][]orm.Assignment[issueRow], 0, len(groups))
	for _, key := range keys {
		g := groups[key]
		drafts = append(drafts, []orm.Assignment[issueRow]{orm.Set(issues.Key(), key), orm.Set(issues.Source, g.Source), orm.Set(issues.Code, g.Code), orm.Set(issues.Route, g.Route), orm.Set(issues.Release, g.Release), orm.Set(issues.Count, g.Count), orm.Set(issues.FirstAt, g.FirstAt), orm.Set(issues.LastAt, g.LastAt), orm.Set(issues.Detail, g.Detail)})
	}
	for len(drafts) > 0 {
		n := min(len(drafts), orm.MaxInsertRows)
		if _, err := orm.UpsertMany(ctx, tx, q, conflict, drafts[:n]); err != nil {
			return 0, err
		}
		drafts = drafts[n:]
	}
	return dropped, nil
}

// UUIDv8 event identities are deterministic within a UUIDv7 receipt and input
// position. Retrying an absent receipt retains every sample's identity too.
func eventID(id model.ID[batch], index int) model.ID[eventRow] {
	var input [24]byte
	bytes := id.Bytes()
	copy(input[:16], bytes[:])
	binary.BigEndian.PutUint64(input[16:], uint64(index))
	sum := sha256.Sum256(input[:])
	var result [16]byte
	copy(result[:], sum[:16])
	result[6] = (result[6] & 15) | 0x80
	result[8] = (result[8] & 63) | 0x80
	return model.IDFromBytes[eventRow](result)
}
