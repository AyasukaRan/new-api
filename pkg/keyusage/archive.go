package keyusage

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/QuantumNous/new-api/common"
)

const ArchivePageLimit = 256

// ReadArchivePage examines a bounded page; ineligible attempts still advance
// Next so long-running leases cannot block later completed attempts forever.
func ReadArchivePage(ctx context.Context, channelID int, after Cursor, limit int) (ArchivePage, error) {
	page := ArchivePage{Items: []ArchiveSnapshot{}}
	if limit < 1 || limit > ArchivePageLimit || !validCursor(after) {
		return page, errors.New("invalid key usage archive page")
	}
	reply, err := run(ctx, channelID, "archive_read", map[string]any{"cursor": after, "limit": limit})
	if err != nil {
		return page, err
	}
	if len(reply.Items) > limit || !validCursor(reply.Next) || reply.Cutoff <= 0 || compareCursor(reply.Next, after) < 0 || !reply.Done && compareCursor(reply.Next, after) <= 0 {
		return page, fmt.Errorf("%w: invalid archive page", ErrUnavailable)
	}
	previous := after
	for _, raw := range reply.Items {
		snapshot := ArchiveSnapshot{Raw: raw}
		if err := common.UnmarshalJsonStr(raw, &snapshot.Event); err != nil || ValidateArchiveSnapshot(snapshot) != nil || snapshot.Event.StartedAt >= reply.Cutoff {
			return page, fmt.Errorf("%w: invalid archive event", ErrUnavailable)
		}
		next := Cursor{StartedAt: snapshot.Event.StartedAt, ID: snapshot.Event.ID}
		if compareCursor(next, previous) <= 0 || compareCursor(next, reply.Next) > 0 {
			return page, fmt.Errorf("%w: invalid archive cursor", ErrUnavailable)
		}
		previous = next
		page.Items = append(page.Items, snapshot)
	}
	page.Next, page.Done, page.Cutoff = reply.Next, reply.Done, reply.Cutoff
	return page, nil
}

// AckArchive may only be called after durable storage acknowledges these exact
// snapshots. A changed attempt remains in Redis for a subsequent archive pass.
func AckArchive(ctx context.Context, channelID int, snapshots []ArchiveSnapshot) ([]ArchiveAck, error) {
	if len(snapshots) > ArchivePageLimit {
		return nil, errors.New("invalid key usage archive acknowledgement")
	}
	if len(snapshots) == 0 {
		return []ArchiveAck{}, nil
	}
	seen := make(map[string]struct{}, len(snapshots))
	for _, snapshot := range snapshots {
		if err := ValidateArchiveSnapshot(snapshot); err != nil {
			return nil, err
		}
		if _, duplicate := seen[snapshot.Event.ID]; duplicate {
			return nil, ErrConflict
		}
		seen[snapshot.Event.ID] = struct{}{}
	}
	reply, err := run(ctx, channelID, "archive_ack", map[string]any{"snapshots": snapshots})
	if err != nil {
		return nil, err
	}
	if len(reply.Acknowledgements) != len(snapshots) {
		return nil, fmt.Errorf("%w: invalid archive acknowledgement", ErrUnavailable)
	}
	for index, acknowledgement := range reply.Acknowledgements {
		if acknowledgement.ID != snapshots[index].Event.ID || (acknowledgement.Status != "deleted" && acknowledgement.Status != "changed" && acknowledgement.Status != "ineligible" && acknowledgement.Status != "missing") {
			return nil, fmt.Errorf("%w: invalid archive acknowledgement", ErrUnavailable)
		}
	}
	return reply.Acknowledgements, nil
}

// ValidateArchiveSnapshot preserves the exact Redis serialization for CAS,
// while ensuring the separately persisted Event describes the same attempt.
func ValidateArchiveSnapshot(snapshot ArchiveSnapshot) error {
	if len(snapshot.Raw) == 0 || len(snapshot.Raw) > 4096 || ValidateEvent(snapshot.Event) != nil || snapshot.Event.Status == "pending" {
		return errors.New("invalid key usage archive snapshot")
	}
	var decoded Event
	if err := common.UnmarshalJsonStr(snapshot.Raw, &decoded); err != nil || !reflect.DeepEqual(decoded, snapshot.Event) {
		return errors.New("key usage archive snapshot does not match its raw event")
	}
	return nil
}

func validCursor(cursor Cursor) bool {
	return cursor.StartedAt == 0 && cursor.ID == "" || cursor.StartedAt > 0 && cursor.StartedAt <= 9007199254740991 && validID(cursor.ID)
}
