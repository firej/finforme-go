package ledger

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"slices"
	"sort"
	"strconv"
	"time"
)

// ReconciliationFingerprints consumes postings of one account in split ID order.
// Backup export can feed its existing stream without rereading the ledger.
type ReconciliationFingerprints struct {
	cutoffs []time.Time
	groups  fingerprints
	buf     [128]byte
}

func NewReconciliationFingerprints(id int64, kind, currency string, placeholder int, dates []time.Time) *ReconciliationFingerprints {
	cutoffs := make([]time.Time, len(dates))
	for i, date := range dates {
		cutoffs[i] = date.AddDate(0, 0, 1)
	}
	slices.SortFunc(cutoffs, time.Time.Compare)
	return &ReconciliationFingerprints{cutoffs: cutoffs, groups: newFingerprints(len(cutoffs), id, kind, currency, placeholder)}
}

// Add returns the index of the first affected cutoff, or the number of dates
// for a posting later than every check.
func (f *ReconciliationFingerprints) Add(id, txID int64, posted time.Time, num, denom int64) (int, error) {
	first := sort.Search(len(f.cutoffs), func(j int) bool { return posted.Before(f.cutoffs[j]) })
	if first == len(f.cutoffs) {
		return first, nil
	}
	if denom <= 0 {
		return 0, fmt.Errorf("invalid split denominator")
	}
	return first, f.groups.add(first, postingBytes(f.buf[:0], id, txID, posted, num, denom))
}

// At looks up a date supplied to NewReconciliationFingerprints.
func (f *ReconciliationFingerprints) At(date time.Time) (string, error) {
	i, ok := slices.BinarySearchFunc(f.cutoffs, date.AddDate(0, 0, 1), time.Time.Compare)
	if !ok {
		return "", fmt.Errorf("unknown reconciliation date %s", date)
	}
	return f.groups.at(i), nil
}

// A group starts at a cutoff index and extends to the next group's start.
// Dates with identical posting histories share a digest. Splitting only when
// the histories diverge lets chronological postings update a single digest.
type fingerprintGroup struct {
	first  int
	digest hash.Hash
}
type fingerprints []fingerprintGroup

func newFingerprints(count int, id int64, kind, currency string, placeholder int) fingerprints {
	newDigest := func() hash.Hash {
		h := sha256.New()
		fmt.Fprintf(h, "%d|%s|%s|%d|", id, kind, currency, placeholder)
		return h
	}
	groups := fingerprints{{0, newDigest()}}
	// Some alternative crypto providers do not implement hash.Cloner.
	if _, ok := groups[0].digest.(hash.Cloner); !ok {
		for i := 1; i < count; i++ {
			groups = append(groups, fingerprintGroup{i, newDigest()})
		}
	}
	return groups
}

func (g *fingerprints) add(first int, line []byte) error {
	groups := *g
	i, found := slices.BinarySearchFunc(groups, first, func(group fingerprintGroup, key int) int { return group.first - key })
	if !found {
		h, err := groups[i-1].digest.(hash.Cloner).Clone()
		if err != nil {
			return err
		}
		groups = slices.Insert(groups, i, fingerprintGroup{first, h})
		*g = groups
	}
	// A late posting can affect several already distinct histories. Always
	// append in split ID order to match the fingerprints stored in old books.
	for _, group := range groups[i:] {
		group.digest.Write(line)
	}
	return nil
}

func (g fingerprints) at(index int) string {
	i, found := slices.BinarySearchFunc(g, index, func(group fingerprintGroup, key int) int { return group.first - key })
	if !found {
		i--
	}
	return hex.EncodeToString(g[i].digest.Sum(nil))
}

// Preserve the original "%d/%d/%s/%d/%d;" encoding without per-row strings.
func postingBytes(dst []byte, id, txID int64, posted time.Time, num, denom int64) []byte {
	dst = strconv.AppendInt(dst, id, 10)
	dst = strconv.AppendInt(append(dst, '/'), txID, 10)
	dst = posted.AppendFormat(append(dst, '/'), "2006-01-02T15:04:05")
	dst = strconv.AppendInt(append(dst, '/'), num, 10)
	dst = strconv.AppendInt(append(dst, '/'), denom, 10)
	return append(dst, ';')
}
