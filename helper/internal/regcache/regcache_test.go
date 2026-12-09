package regcache

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/projectbluefin/media-writer/helper/internal/registry"
)

// upstream is a fake registry: anonymous tokens, one manifest, blobs with
// Range support. It records every blob request's Range header.
type upstream struct {
	mu     sync.Mutex
	blobs  map[string][]byte
	ranges []string
}

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (u *upstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/token" {
		_, _ = w.Write([]byte(`{"token":"t"}`))
		return
	}
	if r.Header.Get("Authorization") != "Bearer t" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/manifests/latest") {
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		_, _ = w.Write([]byte(`{"config":{"digest":"sha256:c","size":2},"layers":[{"digest":"sha256:a","size":1000},{"digest":"sha256:b","size":24}]}`))
		return
	}
	i := strings.LastIndex(r.URL.Path, "/blobs/")
	u.mu.Lock()
	b, ok := u.blobs[r.URL.Path[i+len("/blobs/"):]]
	u.ranges = append(u.ranges, r.Header.Get("Range"))
	u.mu.Unlock()
	if i < 0 || !ok {
		http.NotFound(w, r)
		return
	}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
}

func (u *upstream) seen() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.ranges...)
}

func start(t *testing.T, blobs ...[]byte) (*upstream, *Cache, string) {
	t.Helper()
	u := &upstream{blobs: map[string][]byte{}}
	for _, b := range blobs {
		u.blobs[digestOf(b)] = b
	}
	srv := httptest.NewServer(u)
	t.Cleanup(srv.Close)
	c := New(t.TempDir(), registry.New(srv.URL))
	url, stop, err := c.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	return u, c, url
}

func get(t *testing.T, url, rng string) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	if rng != "" {
		req.Header.Set("Range", rng)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func TestBlobIsCachedAndServedFromDisk(t *testing.T) {
	blob := bytes.Repeat([]byte("layer"), 10000)
	u, c, url := start(t, blob)
	d := digestOf(blob)
	for range 2 {
		code, b := get(t, url+"/v2/tuna-os/x/blobs/"+d, "")
		if code != 200 || !bytes.Equal(b, blob) {
			t.Fatalf("%d, %d bytes", code, len(b))
		}
	}
	if n := len(u.seen()); n != 1 {
		t.Fatalf("upstream asked %d times, want 1", n)
	}
	// The server counts a byte after writing it to the connection, so the
	// counters can lag the client's read by a moment (the client is done as
	// soon as the last byte arrives). Wait for the totals instead.
	deadline := time.Now().Add(10 * time.Second)
	for c.Served("tuna-os/x") != int64(2*len(blob)) || c.HitBytes() != int64(len(blob)) {
		if time.Now().After(deadline) {
			t.Fatalf("served %d hits %d", c.Served("tuna-os/x"), c.HitBytes())
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The engine's in-run resume: a Range request on a cached blob.
	code, b := get(t, url+"/v2/tuna-os/x/blobs/"+d, "bytes=10-")
	if code != http.StatusPartialContent || !bytes.Equal(b, blob[10:]) {
		t.Fatalf("range: %d, %d bytes", code, len(b))
	}
}

func TestPartialBlobResumes(t *testing.T) {
	blob := bytes.Repeat([]byte("0123456789"), 5000)
	u, c, url := start(t, blob)
	d := digestOf(blob)
	name := "sha256_" + strings.TrimPrefix(d, "sha256:")
	if err := os.WriteFile(filepath.Join(c.Dir, name+PartialSuffix), blob[:12345], 0o644); err != nil {
		t.Fatal(err)
	}
	code, b := get(t, url+"/v2/tuna-os/x/blobs/"+d, "")
	if code != 200 || !bytes.Equal(b, blob) {
		t.Fatalf("%d, %d bytes", code, len(b))
	}
	if got := u.seen(); len(got) != 1 || got[0] != "bytes=12345-" {
		t.Fatalf("upstream ranges %q", got)
	}
	if _, err := os.Stat(filepath.Join(c.Dir, name)); err != nil {
		t.Fatal("resumed blob not kept as complete")
	}
	if _, err := os.Stat(filepath.Join(c.Dir, name+PartialSuffix)); !os.IsNotExist(err) {
		t.Fatal("partial left behind")
	}
}

// A try that ended after the last byte but before the check leaves a full
// .partial: the registry answers its Range with 416, and the blob is fetched
// again rather than failing the build.
func TestFullPartialIsFetchedAgain(t *testing.T) {
	blob := bytes.Repeat([]byte("full"), 2000)
	u, c, url := start(t, blob)
	d := digestOf(blob)
	name := "sha256_" + strings.TrimPrefix(d, "sha256:")
	if err := os.WriteFile(filepath.Join(c.Dir, name+PartialSuffix), blob, 0o644); err != nil {
		t.Fatal(err)
	}
	code, b := get(t, url+"/v2/tuna-os/x/blobs/"+d, "")
	if code != 200 || !bytes.Equal(b, blob) {
		t.Fatalf("%d, %d bytes", code, len(b))
	}
	if got := u.seen(); len(got) != 2 || got[0] != "bytes=8000-" || got[1] != "" {
		t.Fatalf("upstream ranges %q", got)
	}
	if _, err := os.Stat(filepath.Join(c.Dir, name)); err != nil {
		t.Fatal("blob not kept as complete")
	}
}

func TestCorruptPartialIsDiscarded(t *testing.T) {
	blob := bytes.Repeat([]byte("abcdefghij"), 1000)
	_, c, url := start(t, blob)
	d := digestOf(blob)
	name := "sha256_" + strings.TrimPrefix(d, "sha256:")
	bad := bytes.Repeat([]byte("X"), 100)
	if err := os.WriteFile(filepath.Join(c.Dir, name+PartialSuffix), bad, 0o644); err != nil {
		t.Fatal(err)
	}
	get(t, url+"/v2/tuna-os/x/blobs/"+d, "")
	for _, n := range []string{name, name + PartialSuffix} {
		if _, err := os.Stat(filepath.Join(c.Dir, n)); !os.IsNotExist(err) {
			t.Fatalf("%s kept after a digest mismatch", n)
		}
	}
}

func TestManifestPassesThroughAndSetsLayerTotal(t *testing.T) {
	_, c, url := start(t)
	code, b := get(t, url+"/v2/tuna-os/x/manifests/latest", "")
	if code != 200 || !strings.Contains(string(b), `"layers"`) {
		t.Fatalf("%d %s", code, b)
	}
	if c.LayerTotal("tuna-os/x") != 1024 {
		t.Fatalf("layer total %d", c.LayerTotal("tuna-os/x"))
	}
	if code, _ := get(t, url+"/v2/tuna-os/x/blobs/sha256:"+strings.Repeat("0", 64), ""); code != http.StatusNotFound {
		t.Fatalf("missing blob: %d", code)
	}
	if code, b := get(t, url+"/token", ""); code != 200 || !strings.Contains(string(b), "token") {
		t.Fatalf("token: %d %s", code, b)
	}
}

func TestDedupeLinksEqualFiles(t *testing.T) {
	cache, other := t.TempDir(), t.TempDir()
	write := func(dir, name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(cache, "sha256_aa", "same")
	write(other, "sha256_aa", "same")
	write(cache, "sha256_bb", "cache")
	write(other, "sha256_bb", "different size")
	write(cache, "sha256_cc.partial", "part")
	write(other, "sha256_cc.partial", "part")
	if freed := Dedupe(cache, other); freed != 4 {
		t.Fatalf("freed %d", freed)
	}
	a, _ := os.Stat(filepath.Join(cache, "sha256_aa"))
	b, _ := os.Stat(filepath.Join(other, "sha256_aa"))
	if !os.SameFile(a, b) {
		t.Fatal("not linked")
	}
	if Size(cache) != int64(len("same")+len("cache")+len("part")) {
		t.Fatalf("size %d", Size(cache))
	}
	// The link outlives the engine's copy.
	if err := os.RemoveAll(other); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(cache, "sha256_aa")); string(got) != "same" {
		t.Fatalf("cache copy lost: %q", got)
	}
}
