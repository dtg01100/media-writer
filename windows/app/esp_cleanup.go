package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Validate before normalizing: trimming separators or cleaning dot components
// would turn an invalid manifest claim into an apparently safe destination.
func validateESPRelativeFile(rel string) error {
	rel = strings.ReplaceAll(rel, `\`, "/")
	for _, part := range strings.Split(rel, "/") {
		if part == "" || part == "." || part == ".." || strings.TrimRight(part, " .") != part || strings.ContainsAny(part, ":<>\"|?*\x00\r\n\t") {
			return fmt.Errorf("invalid ESP ownership path %q", rel)
		}
	}
	return nil
}

// Resolve FAT's case-insensitive spelling without following a symlink, and
// reject ambiguous names on test/other filesystems instead of picking one.
func resolveESPCleanupPath(root, rel string) (string, bool, error) {
	if err := validateESPRelativeFile(rel); err != nil {
		return "", false, err
	}
	info, err := os.Lstat(root)
	if err != nil {
		return "", false, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", false, fmt.Errorf("unsafe ESP root")
	}
	current := root
	parts := strings.Split(strings.ReplaceAll(rel, `\`, "/"), "/")
	for i, part := range parts {
		entries, err := os.ReadDir(current)
		if err != nil {
			return "", false, err
		}
		matched := ""
		for _, entry := range entries {
			if strings.EqualFold(entry.Name(), part) {
				if matched != "" {
					return "", false, fmt.Errorf("ambiguous ESP ownership path %q", rel)
				}
				matched = entry.Name()
			}
		}
		if matched == "" {
			return filepath.Join(current, filepath.Join(parts[i:]...)), false, nil
		}
		current = filepath.Join(current, matched)
		info, err = os.Lstat(current)
		if err != nil {
			return "", false, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", false, fmt.Errorf("symlink in ESP ownership path %q", rel)
		}
		if i != len(parts)-1 && !info.IsDir() {
			return "", false, fmt.Errorf("non-directory in ESP ownership path %q", rel)
		}
		if i == len(parts)-1 && !info.Mode().IsRegular() {
			return "", false, fmt.Errorf("ESP ownership claim is not a regular file: %q", rel)
		}
	}
	return current, true, nil
}

// Legacy configs authorize only this fixed historical staging set. A marker
// never grants ownership of a directory or of future files placed beside it.
func legacyESPCleanupClaims(root string) (map[string]bool, error) {
	claims := map[string]bool{}
	for _, vendor := range []string{"fedora", "redhat", "wootc"} {
		rel := "EFI/" + vendor + "/grub.cfg"
		path, exists, err := resolveESPCleanupPath(root, rel)
		if err != nil {
			return nil, err
		}
		if !exists {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if strings.Contains(string(data), wootcGrubOwnership) {
			claims[normalizeESPPath(rel)] = true
			if vendor == "fedora" {
				for _, name := range []string{"shimx64.efi", "grubx64.efi", "mmx64.efi"} {
					claims["efi/fedora/"+name] = true
				}
			}
		}
	}
	rel := "loader/loader.conf"
	path, exists, err := resolveESPCleanupPath(root, rel)
	if err != nil {
		return nil, err
	}
	if exists {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if strings.Contains(string(data), wootcGrubOwnership) {
			claims[rel] = true
			claims["loader/entries/wootc-deployer.conf"] = true
			claims["loader/entries/wootc.conf"] = true
			for _, name := range []string{"shimx64.efi", "grubx64.efi", "systemd-bootx64.efi"} {
				claims["efi/systemd/"+name] = true
			}
		}
	}
	// Product-specific historical files; other files in EFI/wootc stay intact.
	for _, name := range []string{"deployer-vmlinuz", "deployer-initramfs.img", "phase2-vmlinuz", "phase2-initramfs.img", "wubildr.efi",
		"native-vmlinuz", "native-initramfs.img", "grubenv"} {
		claims["efi/wootc/"+name] = true
	}
	return claims, nil
}

func espCleanupClaims(root string) (map[string]bool, string, bool, error) {
	manifest, exists, err := resolveESPCleanupPath(root, espOwnershipManifest)
	if err != nil {
		return nil, "", false, err
	}
	owned, err := readESPOwnershipFile(manifest)
	if err != nil {
		return nil, "", false, err
	}
	legacy, err := legacyESPCleanupClaims(root)
	if err != nil {
		return nil, "", false, err
	}
	// A modern manifest is authoritative for shared binaries and loader entries.
	// Legacy writers did not record the exact product kernel names or marked
	// config files; those bounded exceptions remain attributable per file.
	for rel := range legacy {
		if !exists || legacyUnrecordedProductFile(rel) {
			owned[rel] = true
		}
	}
	archives, err := signedChainArchiveClaims(root)
	if err != nil {
		return nil, "", false, err
	}
	for rel := range archives {
		owned[rel] = true
	}
	delete(owned, normalizeESPPath(espOwnershipManifest))
	return owned, manifest, exists, nil
}

func cleanupESPOwnedFiles(root string) error { return cleanupESPOwnedFilesWithRemove(root, os.Remove) }

func cleanupESPOwnedFilesWithRemove(root string, remove func(string) error) error {
	claims, manifest, hasManifest, err := espCleanupClaims(root)
	if err != nil {
		return err
	}
	rels := make([]string, 0, len(claims))
	for rel := range claims {
		if !allowedESPCleanupClaim(rel) {
			return fmt.Errorf("ESP cleanup claim outside product files: %q", rel)
		}
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	// Preflight every claim before deleting any file.
	paths := make([]string, 0, len(rels))
	for _, rel := range rels {
		path, exists, err := resolveESPCleanupPath(root, rel)
		if err != nil {
			return err
		}
		if exists {
			paths = append(paths, path)
		}
	}
	for _, path := range paths {
		if err := remove(path); err != nil {
			return fmt.Errorf("remove owned ESP file: %w", err)
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			return fmt.Errorf("owned ESP file removal not verified: %s", path)
		}
	}
	// Recheck the whole plan: a later operation must not conceal a recreated
	// earlier file before the ownership record is discarded.
	for _, rel := range rels {
		_, exists, err := resolveESPCleanupPath(root, rel)
		if err != nil {
			return err
		}
		if exists {
			return fmt.Errorf("owned ESP file remains after cleanup: %s", rel)
		}
	}
	// Ownership evidence is the retry plan. Never erase it before confirming
	// all its files are absent; a partial failure leaves the complete plan.
	if hasManifest {
		if err := remove(manifest); err != nil {
			return fmt.Errorf("remove ESP ownership manifest: %w", err)
		}
		if _, err := os.Lstat(manifest); !os.IsNotExist(err) {
			return fmt.Errorf("ESP manifest removal not verified")
		}
	}
	return pruneEmptyWootcDirs(root, remove)
}

// A manifest may never authorize removal of the Windows or firmware fallback
// namespace. New shared-namespace staging destinations require an explicit rule.
func allowedESPCleanupClaim(rel string) bool {
	rel = normalizeESPPath(rel)
	if strings.HasPrefix(rel, "efi/wootc/") {
		return true
	}
	switch rel {
	case "efi/fedora/grub.cfg", "efi/fedora/shimx64.efi", "efi/fedora/grubx64.efi", "efi/fedora/mmx64.efi", "efi/redhat/grub.cfg",
		"efi/systemd/shimx64.efi", "efi/systemd/grubx64.efi", "efi/systemd/systemd-bootx64.efi",
		"loader/loader.conf", "loader/entries/wootc-deployer.conf", "loader/entries/wootc.conf":
		return true
	}
	return signedChainVendorClaim(rel)
}

// signedChainFiles are the files that the installed Linux system writes into
// EFI/<vendor> when it moves the boot to its own signed chain
// (payload/migration/lib/wootc_chain_verify.py FILES, plus the grub.cfg that
// wootc-esp-sync refreshes). The vendor comes from the installed image, for
// example almalinux or centos, so it is not a fixed list. The claim must still
// name one of these files directly under a vendor directory, and never the
// Windows or firmware fallback namespace.
var signedChainFiles = map[string]bool{"shimx64.efi": true, "grubx64.efi": true, "mmx64.efi": true, "grub.cfg": true}

func signedChainVendorClaim(rel string) bool {
	parts := strings.Split(rel, "/")
	if len(parts) != 3 || parts[0] != "efi" || !signedChainFiles[parts[2]] {
		return false
	}
	switch parts[1] {
	case "", ".", "..", "microsoft", "boot":
		return false
	}
	return true
}

// Namespace existence is not installation evidence: foreign files and empty
// directories preserved by cleanup do not make an installation remain present.
func hasESPOwnedFiles(root string) (bool, error) {
	claims, _, hasManifest, err := espCleanupClaims(root)
	if err != nil {
		return false, err
	}
	if hasManifest {
		return true, nil
	}
	for rel := range claims {
		_, exists, err := resolveESPCleanupPath(root, rel)
		if err != nil {
			return false, err
		}
		if exists {
			return true, nil
		}
	}
	return false, nil
}

func legacyUnrecordedProductFile(rel string) bool {
	switch rel {
	case "efi/wootc/deployer-vmlinuz", "efi/wootc/deployer-initramfs.img", "efi/wootc/phase2-vmlinuz", "efi/wootc/phase2-initramfs.img", "efi/wootc/wubildr.efi",
		"efi/wootc/native-vmlinuz", "efi/wootc/native-initramfs.img", "efi/wootc/grubenv",
		"efi/fedora/grub.cfg", "efi/redhat/grub.cfg", "efi/wootc/grub.cfg", "loader/loader.conf":
		return true
	}
	return false
}

// resolveESPCleanupDir finds an existing directory case-insensitively, with
// the same symlink and ambiguity refusals as resolveESPCleanupPath.
func resolveESPCleanupDir(root, rel string) (string, bool, error) {
	current := root
	for _, part := range strings.Split(rel, "/") {
		entries, err := os.ReadDir(current)
		if err != nil {
			return "", false, err
		}
		matched := ""
		for _, entry := range entries {
			if strings.EqualFold(entry.Name(), part) {
				if matched != "" {
					return "", false, fmt.Errorf("ambiguous ESP directory %q", rel)
				}
				matched = entry.Name()
			}
		}
		if matched == "" {
			return "", false, nil
		}
		current = filepath.Join(current, matched)
		info, err := os.Lstat(current)
		if err != nil {
			return "", false, err
		}
		if !plainDirectory(info) {
			return "", false, nil
		}
	}
	return current, true, nil
}

// plainDirectory excludes symlinks and Windows reparse points (junctions are
// reported as irregular), so cleanup never walks out of the ESP namespace.
func plainDirectory(info os.FileInfo) bool {
	return info.IsDir() && info.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0
}

// The installed Linux system keeps an immutable rollback copy of the signed
// trio it replaced (payload/migration/lib/wootc_esp_transaction.py refresh):
// EFI/wootc/archive/<id>/{shimx64.efi,grubx64.efi,mmx64.efi,hashes.json},
// where hashes.json maps each trio name to its SHA-256 and <id> is the SHA-256
// of Python's json.dumps(hashes, sort_keys=True). The Linux writer does not
// claim these files in the manifest: the manifest is bound to the local mirror
// and to the receipt hash, and a crash between those three writes would block
// every later signed-chain refresh. Cleanup claims an archive only when its
// content proves this exact shape; anything else in EFI/wootc/archive stays.
var signedChainArchiveFiles = []string{"grubx64.efi", "mmx64.efi", "shimx64.efi"}

const signedChainArchiveRecord = "hashes.json"

func signedChainArchiveClaims(root string) (map[string]bool, error) {
	claims := map[string]bool{}
	archive, exists, err := resolveESPCleanupDir(root, "EFI/wootc/archive")
	if err != nil || !exists {
		return claims, err
	}
	entries, err := os.ReadDir(archive)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		dir := filepath.Join(archive, entry.Name())
		info, err := os.Lstat(dir)
		if err != nil {
			return nil, err
		}
		if !plainDirectory(info) || !isLowerSHA256(strings.ToLower(entry.Name())) {
			continue
		}
		ok, err := isSignedChainArchive(dir, strings.ToLower(entry.Name()))
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		base := "efi/wootc/archive/" + strings.ToLower(entry.Name()) + "/"
		for _, name := range append([]string{signedChainArchiveRecord}, signedChainArchiveFiles...) {
			claims[base+name] = true
		}
	}
	return claims, nil
}

func isLowerSHA256(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil && strings.ToLower(value) == value
}

// isSignedChainArchive requires exactly the four archive files, as regular
// files, with every trio hash matching hashes.json and the directory name
// matching the hash of that record.
func isSignedChainArchive(dir, id string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	expected := map[string]bool{signedChainArchiveRecord: true}
	for _, name := range signedChainArchiveFiles {
		expected[name] = true
	}
	if len(entries) != len(expected) {
		return false, nil
	}
	names := map[string]string{}
	for _, entry := range entries {
		lower := strings.ToLower(entry.Name())
		if !expected[lower] || names[lower] != "" {
			return false, nil
		}
		info, err := os.Lstat(filepath.Join(dir, entry.Name()))
		if err != nil {
			return false, err
		}
		if !info.Mode().IsRegular() {
			return false, nil
		}
		names[lower] = entry.Name()
	}
	raw, err := readBoundedFile(filepath.Join(dir, names[signedChainArchiveRecord]), 65536)
	if err != nil || raw == nil {
		return false, err
	}
	var record map[string]string
	if json.Unmarshal(raw, &record) != nil || len(record) != len(signedChainArchiveFiles) {
		return false, nil
	}
	// json.dumps(hashes, sort_keys=True) with Python's default separators.
	parts := make([]string, 0, len(signedChainArchiveFiles))
	for _, name := range signedChainArchiveFiles {
		value, ok := record[name]
		if !ok || !isLowerSHA256(value) {
			return false, nil
		}
		parts = append(parts, fmt.Sprintf("%q: %q", name, value))
		actual, err := fileSHA256(filepath.Join(dir, names[name]))
		if err != nil {
			return false, err
		}
		if actual != value {
			return false, nil
		}
	}
	canonical := sha256.Sum256([]byte("{" + strings.Join(parts, ", ") + "}"))
	return hex.EncodeToString(canonical[:]) == id, nil
}

// readBoundedFile returns nil without error for a file larger than limit.
func readBoundedFile(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(raw)) > limit {
		return nil, err
	}
	return raw, nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// pruneEmptyWootcDirs removes directories in EFI/wootc that are empty after
// the owned files are gone, deepest first, and EFI/wootc itself when empty.
// A directory that still holds anything (a foreign file, or a directory that
// holds one) stays, and so does every directory outside EFI/wootc.
func pruneEmptyWootcDirs(root string, remove func(string) error) error {
	dir, exists, err := resolveESPCleanupDir(root, "EFI/wootc")
	if err != nil || !exists {
		return err
	}
	_, err = pruneEmptyDir(dir, remove)
	return err
}

// pruneEmptyDir reports whether dir was removed.
func pruneEmptyDir(dir string, remove func(string) error) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		child := filepath.Join(dir, entry.Name())
		info, err := os.Lstat(child)
		if err != nil {
			return false, err
		}
		if plainDirectory(info) {
			if _, err := pruneEmptyDir(child, remove); err != nil {
				return false, err
			}
		}
	}
	// Decide on a fresh listing: only an empty directory is removed.
	if entries, err = os.ReadDir(dir); err != nil || len(entries) != 0 {
		return false, err
	}
	if err := remove(dir); err != nil {
		if entries, rerr := os.ReadDir(dir); rerr == nil && len(entries) != 0 {
			return false, nil // something arrived meanwhile; it is not ours to remove
		}
		return false, fmt.Errorf("remove empty ESP directory: %w", err)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		return false, fmt.Errorf("empty ESP directory removal not verified: %s", dir)
	}
	return true, nil
}
