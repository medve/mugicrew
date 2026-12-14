package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"time"

	"jayulabs.org/mugicrew/cfglayer"
)

// Only machine-local settings may shorten the lifespan of local diagnostics.
// Size is the serialized field payload, excluding Dolt storage overhead.
const rowBytes = "OCTET_LENGTH(id)+OCTET_LENGTH(stamp)+OCTET_LENGTH(bead)+OCTET_LENGTH(source)+OCTET_LENGTH(category)+OCTET_LENGTH(detail)"
const defaultDays = 90
const defaultMB = 100

type retention struct {
	Days int64 `toml:"retention_days"`
	MB   int64 `toml:"max_mb"`
}

func readRetention(path string) (retention, error) {
	cfg := struct {
		Stalls retention `toml:"stalls"`
	}{retention{defaultDays, defaultMB}}
	md, state := cfglayer.DecodeMeta(path, &cfg)
	for _, k := range md.Undecoded() {
		if len(k) > 0 && k[0] == "stalls" {
			return retention{}, fmt.Errorf("unknown local stalls setting %q; cleanup skipped", k.String())
		}
	}
	p := cfg.Stalls
	if state == cfglayer.Unusable || p.Days < 1 || p.Days > 106751 || p.MB < 1 || p.MB > 9223372036854 {
		return retention{}, errors.New("invalid local [stalls] retention_days or max_mb; cleanup skipped")
	}
	return p, nil
}

func checkImportSize(rows []stallRow, p retention, used int64) error {
	remaining := p.MB*1_000_000 - used
	for _, r := range rows {
		remaining -= int64(len(r.ID) + len(r.Stamp) + len(r.Bead) + len(r.Source) + len(r.Category) + len(r.Detail))
		if len(r.Detail) > 48000 || remaining < 0 {
			return errors.New("journal exceeds the configured size or per-record limit; no data imported")
		}
	}
	return nil
}

func (p retention) cutoff(now time.Time) time.Time {
	return now.UTC().Add(-time.Duration(p.Days) * 24 * time.Hour)
}

func journalSize(query func(string) ([][]string, error)) (int64, error) {
	rows, err := query("SELECT CAST(COALESCE(SUM(" + rowBytes + "),0) AS SIGNED) FROM mugicrew_stalls")
	if err != nil {
		return 0, err
	}
	if len(rows) != 1 || len(rows[0]) != 1 {
		return 0, errors.New("unexpected stall journal size")
	}
	return strconv.ParseInt(rows[0][0], 10, 64)
}

// Run the ordered scan only on overflow. Retain the newest whole rows, with a
// stable tie break even when an entire batch shares a timestamp.
func trimHistory(p retention, query func(string) ([][]string, error), exec func(string) (string, error)) error {
	size, err := journalSize(query)
	if err != nil {
		return err
	}
	budget := p.MB * 1_000_000
	if size <= budget {
		return nil
	}
	rows, err := query(fmt.Sprintf("SELECT stamp,id FROM (SELECT stamp,id,SUM(%s) OVER (ORDER BY stamp DESC,id DESC ROWS UNBOUNDED PRECEDING) AS used_bytes FROM mugicrew_stalls) AS ranked WHERE used_bytes > %d ORDER BY stamp DESC,id DESC LIMIT 1", rowBytes, budget))
	if err != nil || len(rows) == 0 {
		return err
	}
	if len(rows[0]) != 2 {
		return errors.New("unexpected stall journal boundary")
	}
	stamp, id := stallHex(rows[0][0]), stallHex(rows[0][1])
	_, err = exec("DELETE FROM mugicrew_stalls WHERE (stamp < " + stamp + " OR (stamp = " + stamp + " AND id <= " + id + "))")
	return err
}

func expireMetrics(now time.Time, base string) error {
	p, err := readRetention(cfglayer.LocalPath("."))
	if err != nil {
		return err
	}
	if err := ensureLocal(); err != nil {
		return err
	}
	// Older Markdown imports stored a line number instead of a timestamp.
	// Age them from upgrade and preserve original order within that second.
	_, err = stallSQL("UPDATE mugicrew_stalls SET stamp=CONCAT(" + stallHex(now.UTC().Format("2006-01-02T15:04:05.")) + ",RIGHT(stamp,9),'Z') WHERE source='legacy' AND CHAR_LENGTH(stamp)=12")
	if err != nil {
		return err
	}
	_, err = stallSQL("DELETE FROM mugicrew_stalls WHERE stamp < " + stallHex(p.cutoff(now).Format(stampFormat)))
	if err != nil {
		return err
	}
	if err := trimHistory(p, readStalls, stallSQL); err != nil {
		return err
	}
	return expireOutputs(filepath.Join(base, "test-queue"), p.cutoff(now), readStalls)
}
