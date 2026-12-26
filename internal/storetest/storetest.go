// Package storetest builds small Firefox profiles for tests, so they need no
// installed Firefox. It writes only the parts of the format gusset reads.
package storetest

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite" // the driver behind the stores built here
)

// Profile creates a profile with extID installed under uuid and no settings yet.
func Profile(t *testing.T, extID, uuid string) string {
	t.Helper()
	dir := t.TempDir()
	prefs := `user_pref("extensions.webextensions.uuids", "{\"` + extID + `\":\"` + uuid + `\"}");` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "prefs.js"), []byte(prefs), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// DBPath is where Write puts the storage.local database of uuid.
func DBPath(profile, uuid string) string {
	return filepath.Join(profile, "storage", "default", "moz-extension+++"+uuid+"^userContextId=4294967295", "idb", "1store.sqlite")
}

// Write replaces the extension's settings. A value over 100 bytes goes in a file
// beside the database, as Firefox does with large ones. at becomes the store's
// modification time.
func Write(t *testing.T, profile, uuid string, settings map[string]string, at time.Time) {
	t.Helper()
	db := DBPath(profile, uuid)
	files := filepath.Join(filepath.Dir(db), "1store.files")
	if err := os.RemoveAll(filepath.Dir(db)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(files, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(filepath.Dir(db)), ".metadata-v2"), []byte("moz-extension://"+uuid), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := sql.Open("sqlite", "file:"+db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	exec := func(q string, args ...any) {
		if _, err := c.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TABLE database (name TEXT, origin TEXT)")
	exec("INSERT INTO database VALUES ('webExtensions-storage-local', ?)", "moz-extension://"+uuid)
	exec("CREATE TABLE file (id INTEGER PRIMARY KEY, refcount INTEGER)")
	exec("CREATE TABLE object_data (object_store_id INTEGER, key BLOB, file_ids TEXT, data BLOB, PRIMARY KEY (object_store_id, key)) WITHOUT ROWID")
	n := 0
	for k, v := range settings {
		key := []byte{0x30}
		for i := range len(k) {
			key = append(key, k[i]+1)
		}
		if len(v) <= 100 {
			exec("INSERT INTO object_data VALUES (1, ?, NULL, ?)", key, []byte(v))
			continue
		}
		n++
		if err := os.WriteFile(filepath.Join(files, fmt.Sprint(n)), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
		exec("INSERT INTO file VALUES (?, 1)", n)
		exec("INSERT INTO object_data VALUES (1, ?, ?, 0)", key, fmt.Sprintf(".%d", n))
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{db, files} {
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
}

// Read returns the settings of an extension, or nil if it has none.
func Read(t *testing.T, profile, uuid string) map[string]string {
	t.Helper()
	db := DBPath(profile, uuid)
	if _, err := os.Stat(db); err != nil {
		return nil
	}
	c, err := sql.Open("sqlite", "file:"+db+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	rows, err := c.Query("SELECT key, file_ids, data FROM object_data")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var key, data []byte
		var ids sql.NullString
		if err := rows.Scan(&key, &ids, &data); err != nil {
			t.Fatal(err)
		}
		for i := range key[1:] {
			key[i+1]--
		}
		if ids.Valid {
			if data, err = os.ReadFile(filepath.Join(filepath.Dir(db), "1store.files", ids.String[1:])); err != nil {
				t.Fatal(err)
			}
		}
		out[string(key[1:])] = string(data)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
