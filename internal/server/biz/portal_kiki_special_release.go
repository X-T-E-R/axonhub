package biz

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/mod/semver"
)

var ErrKikiUpdaterAssetNotFound = errors.New("kiki updater asset not found")

const defaultKikiSpecialReleasesDir = "/opt/axonhub/kiki-special-releases"

const defaultKikiSpecialEditionLabel = "课题组特制版"

var kikiSpecialPackageSuffixes = map[string]string{
	"windows-x64": "_x64-setup.exe",
	"macos-arm64": "_aarch64.dmg",
}

type kikiSpecialTarget struct {
	File        string `json:"file"`
	ContentType string `json:"contentType"`
	Note        string `json:"note"`
}

type kikiSpecialManifest struct {
	Version      string                       `json:"version"`
	Tag          string                       `json:"tag"`
	EditionLabel string                       `json:"editionLabel"`
	Targets      map[string]kikiSpecialTarget `json:"targets"`
}

type kikiSpecialRelease struct {
	version         string
	explicitVersion bool
	tag             string
	editionLabel    string
	targets         map[string]kikiSpecialTarget
}

func kikiSpecialReleasesDir() string {
	if dir := os.Getenv("AXONHUB_KIKI_SPECIAL_RELEASES_DIR"); dir != "" {
		return dir
	}
	return defaultKikiSpecialReleasesDir
}

func kikiSpecialFileInfo(root *os.Root, name string) (fs.FileInfo, bool) {
	if !filepath.IsLocal(name) || filepath.Clean(name) != name || strings.HasPrefix(name, ".") ||
		strings.ContainsAny(name, `/\:`) || strings.Contains(name, "..") {
		return nil, false
	}
	info, err := root.Lstat(name)
	return info, err == nil && info.Mode().IsRegular() && info.Size() > 0
}

func openKikiSpecialFile(root *os.Root, name string) (*os.File, fs.FileInfo) {
	before, ok := kikiSpecialFileInfo(root, name)
	if !ok {
		return nil, nil
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, nil
	}
	after, err := file.Stat()
	if err != nil || !os.SameFile(before, after) || !after.Mode().IsRegular() || after.Size() == 0 {
		_ = file.Close()
		return nil, nil
	}
	return file, after
}

func currentKikiSpecialRelease() kikiSpecialRelease {
	root, err := os.OpenRoot(kikiSpecialReleasesDir())
	if err != nil {
		return kikiSpecialRelease{}
	}
	defer root.Close()
	return readKikiSpecialRelease(root)
}

func readKikiSpecialRelease(root *os.Root) kikiSpecialRelease {
	// List auto-discovered inputs before opening the manifest. This lets a publisher
	// reserve targets in a manifest before moving files, then commit via manifest rename.
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return kikiSpecialRelease{}
	}
	manifest, ok := readKikiSpecialManifest(root)
	if !ok {
		return kikiSpecialRelease{}
	}
	version := normalizeKikiSpecialVersion(manifest.Version)
	explicitVersion := version != ""
	if version == "" {
		version = normalizeKikiSpecialVersion(manifest.Tag)
	}
	release := kikiSpecialRelease{
		version:         version,
		explicitVersion: explicitVersion,
		tag:             strings.TrimSpace(manifest.Tag),
		editionLabel:    strings.TrimSpace(manifest.EditionLabel),
		targets:         make(map[string]kikiSpecialTarget),
	}
	if release.editionLabel == "" {
		release.editionLabel = defaultKikiSpecialEditionLabel
	}

	for key := range allowedKikiReleaseTargets {
		if strings.HasSuffix(key, ".sha256") {
			continue
		}
		target := manifest.Targets[key]
		if target.File == "" {
			target.File = discoverKikiSpecialFile(root, entries, key, version)
		}
		if _, ok := kikiSpecialFileInfo(root, target.File); !ok {
			continue
		}
		if !explicitVersion && version == "" {
			if inferred := kikiSpecialFilenameVersion(target.File, key); semver.Compare(inferred, release.version) > 0 {
				release.version = inferred
			}
		}
		if target.Note = strings.TrimSpace(target.Note); target.Note == "" {
			target.Note = defaultKikiSpecialNote(key, release.editionLabel)
		}
		release.targets[key] = target

		checksumKey := key + ".sha256"
		checksum := manifest.Targets[checksumKey]
		if checksum.File == "" {
			checksum.File = target.File + ".sha256"
		}
		if _, ok := kikiSpecialFileInfo(root, checksum.File); ok {
			release.targets[checksumKey] = checksum
		}
	}
	return release
}

func readKikiSpecialManifest(root *os.Root) (kikiSpecialManifest, bool) {
	var manifest kikiSpecialManifest
	if _, err := root.Lstat("manifest.json"); os.IsNotExist(err) {
		return manifest, true
	}
	file, _ := openKikiSpecialFile(root, "manifest.json")
	if file == nil {
		return manifest, false
	}
	defer file.Close()
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(data) > limit || json.Unmarshal(data, &manifest) != nil {
		return kikiSpecialManifest{}, false
	}
	return manifest, true
}

func normalizeKikiSpecialVersion(value string) string {
	version := "v" + strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(value), "kiki-"), "v")
	if semver.IsValid(version) {
		return version
	}
	return ""
}

func kikiSpecialFilenameVersion(filename, target string) string {
	suffix := kikiSpecialPackageSuffixes[target]
	if suffix == "" || !strings.HasPrefix(filename, "Kiki_") || !strings.HasSuffix(filename, suffix) {
		return ""
	}
	return normalizeKikiSpecialVersion(strings.TrimSuffix(strings.TrimPrefix(filename, "Kiki_"), suffix))
}

func discoverKikiSpecialFile(root *os.Root, entries []fs.DirEntry, target, version string) string {
	var best, bestVersion string
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		name := entry.Name()
		candidateVersion := kikiSpecialFilenameVersion(name, target)
		if candidateVersion == "" || (version != "" && candidateVersion != version) || semver.Compare(candidateVersion, bestVersion) <= 0 {
			continue
		}
		if _, ok := kikiSpecialFileInfo(root, name); ok {
			best, bestVersion = name, candidateVersion
		}
	}
	return best
}

func defaultKikiSpecialNote(target, label string) string {
	switch target {
	case "windows-x64":
		return "本站直连 · " + label + "（内置 Git Bash & 自动继续 · 零依赖免装 Git）"
	case "macos-arm64":
		return "本站直连 · " + label + "（M1–M4 · 内置自动继续）"
	default:
		return "本站直连 · " + label
	}
}

func (release kikiSpecialRelease) merge(public *KikiReleaseSnapshot) *KikiReleaseSnapshot {
	if len(release.targets) == 0 {
		return public
	}
	merged := KikiReleaseSnapshot{ReleaseURL: defaultKikiReleasesWebURL, Assets: map[string]string{}}
	if public != nil {
		merged = *public
		merged.Assets = maps.Clone(public.Assets)
	}
	if release.version != "" && (release.explicitVersion || semver.Compare(release.version, normalizeKikiSpecialVersion(merged.Version)) >= 0) {
		merged.Version = release.version
		merged.Tag = release.tag
		if merged.Tag == "" {
			merged.Tag = "kiki-" + release.version
		}
		merged.Prerelease = semver.Prerelease(release.version) != ""
	}
	merged.SpecialEdition = true
	merged.EditionLabel = release.editionLabel
	merged.SpecialTargets = make(map[string]string, len(release.targets))
	for key, target := range release.targets {
		if !strings.HasSuffix(key, ".sha256") {
			merged.SpecialTargets[key] = target.Note
		}
	}
	return &merged
}

func openKikiSpecialStream(key string) *KikiMirrorStream {
	root, err := os.OpenRoot(kikiSpecialReleasesDir())
	if err != nil {
		return nil
	}
	defer root.Close()
	target := readKikiSpecialRelease(root).targets[key]
	file, info := openKikiSpecialFile(root, target.File)
	if file == nil {
		return nil
	}
	contentType := strings.TrimSpace(target.ContentType)
	if _, _, err := mime.ParseMediaType(contentType); err != nil {
		switch filepath.Ext(target.File) {
		case ".exe":
			contentType = "application/vnd.microsoft.portable-executable"
		case ".dmg":
			contentType = "application/x-apple-diskimage"
		case ".sha256":
			contentType = "text/plain; charset=utf-8"
		default:
			contentType = "application/octet-stream"
		}
	}
	return &KikiMirrorStream{
		Body:          file,
		ContentLength: info.Size(),
		ContentType:   contentType,
		Filename:      sanitizeMirrorFilename(info.Name(), key),
	}
}

// OpenKikiUpdaterStream opens a read-only desktop auto-updater metadata or binary file
// inside <specialReleasesDir>/updater with OS-jailed path traversal & symlink protection.
func (s *PortalService) OpenKikiUpdaterStream(rawPath string) (*KikiMirrorStream, int, error) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(rawPath), "/")
	if trimmed == "" || strings.ContainsAny(trimmed, `\:`) {
		return nil, http.StatusNotFound, ErrKikiUpdaterAssetNotFound
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return nil, http.StatusNotFound, ErrKikiUpdaterAssetNotFound
		}
	}
	if path.Clean(trimmed) != trimmed {
		return nil, http.StatusNotFound, ErrKikiUpdaterAssetNotFound
	}
	segments := strings.Split(trimmed, "/")
	if len(segments) == 0 || len(segments) > 6 {
		return nil, http.StatusNotFound, ErrKikiUpdaterAssetNotFound
	}
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") {
			return nil, http.StatusNotFound, ErrKikiUpdaterAssetNotFound
		}
	}

	nativeRel := filepath.Join(segments...)
	if !filepath.IsLocal(nativeRel) {
		return nil, http.StatusNotFound, ErrKikiUpdaterAssetNotFound
	}

	root, err := os.OpenRoot(filepath.Join(kikiSpecialReleasesDir(), "updater"))
	if err != nil {
		return nil, http.StatusNotFound, ErrKikiUpdaterAssetNotFound
	}
	defer root.Close()

	before, err := root.Lstat(nativeRel)
	if err != nil || !before.Mode().IsRegular() || before.Size() <= 0 {
		return nil, http.StatusNotFound, ErrKikiUpdaterAssetNotFound
	}
	file, err := root.Open(nativeRel)
	if err != nil {
		return nil, http.StatusNotFound, ErrKikiUpdaterAssetNotFound
	}
	after, err := file.Stat()
	if err != nil || !os.SameFile(before, after) || !after.Mode().IsRegular() || after.Size() <= 0 {
		_ = file.Close()
		return nil, http.StatusNotFound, ErrKikiUpdaterAssetNotFound
	}

	var contentType string
	switch strings.ToLower(filepath.Ext(after.Name())) {
	case ".json":
		contentType = "application/json; charset=utf-8"
	case ".yml", ".yaml":
		contentType = "application/yaml; charset=utf-8"
	case ".sha256", ".txt", ".sig", ".minisig":
		contentType = "text/plain; charset=utf-8"
	case ".exe":
		contentType = "application/vnd.microsoft.portable-executable"
	case ".dmg":
		contentType = "application/x-apple-diskimage"
	case ".zip":
		contentType = "application/zip"
	case ".tgz", ".gz":
		contentType = "application/gzip"
	default:
		contentType = "application/octet-stream"
	}

	return &KikiMirrorStream{
		Body:          file,
		ContentLength: after.Size(),
		ContentType:   contentType,
		Filename:      sanitizeMirrorFilename(after.Name(), "updater"),
	}, http.StatusOK, nil
}
