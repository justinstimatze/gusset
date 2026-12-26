package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// housekeeping names the storage.local keys an extension rewrites by itself, as
// caches or counters. They travel with the rest but do not count as a change to
// the settings: uBlock Origin refreshes its filter lists while the browser sits
// idle, and without this the last machine used would look like the last one
// edited. A trailing * matches any ending.
var housekeeping = map[string][]string{
	"uBlock0@raymondhill.net": {
		"cache/*", "assetCacheRegistry", "assetSourceRegistry", "availableFilterLists",
		"compiledMagic", "selfieMagic", "cachedManagedStorage",
		"version", "versionUpdateTime",
		"localStorage", // dashboard window state
		"requestStats", "blockedRequestCount", "allowedRequestCount",
	},
}

func isHousekeeping(extID, key string) bool {
	return slices.ContainsFunc(housekeeping[extID], func(p string) bool {
		if prefix, ok := strings.CutSuffix(p, "*"); ok {
			return strings.HasPrefix(key, prefix)
		}
		return key == p
	})
}

// Fingerprint hashes the settings in a snapshot directory. It is the same on
// every machine that holds the same settings: the origin and UUID, which differ
// per machine, are left out, and so are the extension's housekeeping keys.
func Fingerprint(snapshotDir string) (string, error) {
	meta, err := readMeta(snapshotDir)
	if err != nil {
		return "", err
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(snapshotDir, "storage.sqlite")+"?mode=ro")
	if err != nil {
		return "", err
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query("SELECT object_store_id, key, file_ids, data FROM object_data ORDER BY object_store_id, key")
	if err != nil {
		return "", fmt.Errorf("fingerprint: %w", err)
	}
	defer func() { _ = rows.Close() }()

	h := sha256.New()
	for rows.Next() {
		var storeID int64
		var key, data []byte
		var fileIDs sql.NullString
		if err := rows.Scan(&storeID, &key, &fileIDs, &data); err != nil {
			return "", fmt.Errorf("fingerprint: %w", err)
		}
		if isHousekeeping(meta.ExtensionID, keyName(key)) {
			continue
		}
		field(h, strconv.AppendInt(nil, storeID, 10))
		field(h, key)
		field(h, data)
		// Large values sit in numbered files. Hash what is in them; the numbers
		// are handed out per database.
		for _, id := range strings.Fields(fileIDs.String) {
			n, err := strconv.Atoi(strings.TrimLeft(id, "-./"))
			if err != nil {
				return "", fmt.Errorf("fingerprint: bad file id %q", id)
			}
			b, err := os.ReadFile(filepath.Join(snapshotDir, "files", strconv.Itoa(n)))
			if err != nil {
				return "", fmt.Errorf("fingerprint: %w", err)
			}
			field(h, b)
		}
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("fingerprint: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func field(h hash.Hash, b []byte) {
	h.Write(binary.AppendUvarint(nil, uint64(len(b))))
	h.Write(b)
}

// keyName decodes an IndexedDB string key: a 0x30 type byte, then each ASCII
// character plus one. Anything else decodes to "", which matches no
// housekeeping name and so counts as a setting.
func keyName(k []byte) string {
	if len(k) == 0 || k[0] != 0x30 {
		return ""
	}
	out := make([]byte, 0, len(k)-1)
	for _, b := range k[1:] {
		if b == 0 || b > 0x7f {
			return ""
		}
		out = append(out, b-1)
	}
	return string(out)
}
