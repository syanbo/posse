package androiddevice

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	maxArchiveMembers = 4096
	maxArchiveBytes   = 12 << 30
)

var expansionName = regexp.MustCompile(`^(?:main|patch)\.[0-9]+\.([A-Za-z][A-Za-z0-9_]*(?:\.[A-Za-z0-9_]+)+)\.obb$`)

func (d Device) expandAndroidPackages(ctx context.Context, files []string) ([]string, map[string][]string, func(), error) {
	var apks []string
	data := map[string][]string{}
	tmp, err := os.MkdirTemp("", "posse-android-install-*")
	if err != nil {
		return nil, nil, nil, err
	}
	cleanup := func() { _ = os.RemoveAll(tmp) }
	for i, file := range files {
		if err = ctx.Err(); err != nil {
			break
		}
		var st os.FileInfo
		st, err = os.Stat(file)
		if err != nil {
			break
		}
		if !filepath.IsAbs(file) || !st.Mode().IsRegular() {
			err = errors.New("select a regular Android package file")
			break
		}
		switch strings.ToLower(filepath.Ext(file)) {
		case ".apk":
			apks = append(apks, file)
		case ".apks", ".apkm", ".xapk":
			var selected, expansions []string
			selected, expansions, err = d.extractAndroidPackage(ctx, file, filepath.Join(tmp, strconv.Itoa(i)))
			if err == nil {
				apks = append(apks, selected...)
				for _, item := range expansions {
					pkg := expansionName.FindStringSubmatch(filepath.Base(item))[1]
					data[pkg] = append(data[pkg], item)
				}
			}
		default:
			err = errors.New("unsupported Android package format")
		}
		if err != nil {
			break
		}
	}
	if err != nil {
		cleanup()
		return nil, nil, nil, err
	}
	return apks, data, cleanup, nil
}
func (d Device) extractAndroidPackage(ctx context.Context, file, dir string) ([]string, []string, error) {
	r, err := zip.OpenReader(file)
	if err != nil {
		return nil, nil, errors.New("invalid Android package archive")
	}
	defer r.Close()
	var apks, obbs []*zip.File
	var total uint64
	seen := map[string]bool{}
	var toc *zip.File
	if len(r.File) > maxArchiveMembers {
		return nil, nil, errors.New("Android package archive is too large")
	}
	for _, item := range r.File {
		name := strings.TrimSuffix(item.Name, "/")
		key := strings.ToLower(name)
		if !fs.ValidPath(name) || strings.ContainsAny(name, "\\:\x00") || seen[key] || !item.FileInfo().Mode().IsRegular() && !item.FileInfo().IsDir() {
			return nil, nil, errors.New("invalid Android package archive")
		}
		seen[key] = true
		if item.UncompressedSize64 > maxArchiveBytes-total {
			return nil, nil, errors.New("Android package archive is too large")
		}
		total += item.UncompressedSize64
		if item.FileInfo().IsDir() {
			continue
		}
		switch path.Ext(key) {
		case ".apk":
			apks = append(apks, item)
		case ".obb":
			if !expansionName.MatchString(path.Base(name)) {
				return nil, nil, errors.New("unsupported Android expansion filename")
			}
			obbs = append(obbs, item)
		}
		if key == "toc.pb" {
			toc = item
		}
	}
	if len(apks) == 0 {
		return nil, nil, errors.New("no APK files in Android package archive")
	}
	if err = os.Mkdir(dir, 0700); err != nil {
		return nil, nil, err
	}
	remaining := int64(maxArchiveBytes)
	var paths []string
	if toc != nil {
		paths, err = d.selectBundleAPKs(ctx, file, dir, toc, apks, &remaining)
		if err != nil {
			return nil, nil, err
		}
	} else {
		for _, item := range apks {
			p, err := copyArchiveMember(ctx, dir, item, &remaining)
			if err != nil {
				return nil, nil, err
			}
			paths = append(paths, p)
		}
	}
	var expansions []string
	for _, item := range obbs {
		p, err := copyArchiveMember(ctx, dir, item, &remaining)
		if err != nil {
			return nil, nil, err
		}
		expansions = append(expansions, p)
	}
	return paths, expansions, nil
}
func copyArchiveMember(ctx context.Context, dir string, item *zip.File, remaining *int64) (string, error) {
	dst := filepath.Join(dir, filepath.FromSlash(item.Name))
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return "", err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	in, err := item.Open()
	var written int64
	if err == nil {
		limit := *remaining
		written, err = io.Copy(out, io.LimitReader(&packageReader{ctx, in}, limit+1))
		_ = in.Close()
		if err == nil && written > limit {
			err = errors.New("Android package archive is too large")
		} else if err == nil {
			*remaining -= written
		}
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(dst)
		return "", err
	}
	return dst, nil
}

type packageReader struct {
	ctx context.Context
	r   io.Reader
}

func (r *packageReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(b)
}

func (d Device) packageDeviceSpec(ctx context.Context) (bundleDeviceSpec, error) {
	var spec bundleDeviceSpec
	prop := func(key string) (string, error) {
		s, err := d.run(ctx, "shell", "getprop", key)
		return strings.TrimSpace(s), err
	}
	abi, err := prop("ro.product.cpu.abilist")
	if err != nil {
		return spec, err
	}
	if abi == "" {
		abi, err = prop("ro.product.cpu.abi")
		if err != nil {
			return spec, err
		}
	}
	sdk, err := prop("ro.build.version.sdk")
	if err != nil {
		return spec, err
	}
	locale, err := d.run(ctx, "shell", "settings", "--user", "current", "get", "system", "system_locales")
	if err != nil || strings.TrimSpace(locale) == "" || strings.TrimSpace(locale) == "null" {
		locale, err = prop("persist.sys.locale")
		if err != nil {
			return spec, err
		}
	}
	if locale == "" {
		locale, err = prop("ro.product.locale")
		if err != nil {
			return spec, err
		}
	}
	dpi, err := d.run(ctx, "shell", "wm", "density")
	if err != nil {
		return spec, err
	}
	words := strings.Fields(dpi)
	if len(words) == 0 {
		return spec, errors.New("could not read the Android device package configuration")
	}
	spec.SDK, _ = strconv.Atoi(sdk)
	spec.Density, _ = strconv.Atoi(words[len(words)-1])
	for _, v := range strings.Split(abi, ",") {
		if v = strings.TrimSpace(v); v != "" {
			spec.ABIs = append(spec.ABIs, v)
		}
	}
	for _, v := range strings.Split(locale, ",") {
		if v = strings.TrimSpace(v); v != "" {
			spec.Locales = append(spec.Locales, strings.ReplaceAll(v, "_", "-"))
		}
	}
	if spec.SDK <= 0 || spec.Density <= 0 || len(spec.ABIs) == 0 || len(spec.Locales) == 0 {
		return spec, errors.New("could not read the Android device package configuration")
	}
	return spec, nil
}

func (d Device) selectBundleAPKs(ctx context.Context, file, dir string, toc *zip.File, apks []*zip.File, remaining *int64) ([]string, error) {
	const maxTOC = 8 << 20
	if toc.UncompressedSize64 > maxTOC {
		return nil, errors.New("Android package archive is too large")
	}
	stream, err := toc.Open()
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(&packageReader{ctx, stream}, maxTOC+1))
	_ = stream.Close()
	if err != nil {
		return nil, err
	}
	if len(raw) > maxTOC {
		return nil, errors.New("Android package archive is too large")
	}
	var names []string
	if unconditionalUniversal(raw) {
		names = []string{"universal.apk"}
	} else {
		spec, e := d.packageDeviceSpec(ctx)
		if e != nil {
			return nil, e
		}
		names, e = bundleAPKPaths(raw, spec)
		if errors.Is(e, errUnsupportedBundle) {
			return extractWithBundletool(ctx, file, dir, spec)
		}
		if e != nil {
			return nil, e
		}
	}
	available := map[string]*zip.File{}
	for _, item := range apks {
		available[item.Name] = item
	}
	var paths []string
	for _, name := range names {
		item := available[name]
		if item == nil {
			return nil, errInvalidBundle
		}
		dst, e := copyArchiveMember(ctx, dir, item, remaining)
		if e != nil {
			return nil, e
		}
		paths = append(paths, dst)
	}
	return paths, nil
}

func extractWithBundletool(ctx context.Context, file, dir string, config bundleDeviceSpec) ([]string, error) {
	bin, err := exec.LookPath("bundletool")
	if err != nil {
		for _, candidate := range []string{"/opt/homebrew/bin/bundletool", "/usr/local/bin/bundletool"} {
			if _, err = exec.LookPath(candidate); err == nil {
				bin = candidate
				break
			}
		}
	}
	if bin == "" {
		return nil, errors.New("install bundletool to select APKs for this Android device, or use a universal APK")
	}
	spec, err := json.Marshal(config)
	if err != nil {
		return nil, err
	}
	specFile := filepath.Join(dir, "device.json")
	if err = os.WriteFile(specFile, spec, 0600); err != nil {
		return nil, err
	}
	dst := filepath.Join(dir, "selected")
	if err = exec.CommandContext(ctx, bin, "extract-apks", "--apks="+file, "--output-dir="+dst, "--device-spec="+specFile).Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("bundletool could not select compatible APKs for this Android device")
	}
	var matches []string
	err = filepath.WalkDir(dst, func(p string, ent fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if ent.Type().IsRegular() && strings.EqualFold(filepath.Ext(p), ".apk") {
			matches = append(matches, p)
		}
		return nil
	})
	if err == nil && len(matches) == 0 {
		err = errors.New("no APK files in Android package archive")
	}
	return matches, err
}
func (d Device) installAndroidExpansions(ctx context.Context, pkg string, files []string) error {
	if len(files) == 0 {
		return nil
	}
	dir := "/sdcard/Android/obb/" + pkg
	for _, file := range files {
		match := expansionName.FindStringSubmatch(filepath.Base(file))
		if len(match) != 2 || match[1] != pkg {
			return errors.New("Android expansion file does not match the selected package")
		}
	}
	if _, err := d.run(ctx, "shell", "mkdir", "-p", quote(dir)); err != nil {
		return err
	}
	for _, file := range files {
		if err := d.Upload(ctx, file, dir); err != nil {
			if err.Error() != "a file with this name already exists on Android" {
				return err
			}
			// 重试只复用已有的同内容 OBB，不能覆盖其他安装留下的数据。
			sum, e := d.run(ctx, "shell", "sha256sum", quote(dir+"/"+filepath.Base(file)))
			if e != nil {
				return e
			}
			in, e := os.Open(file)
			if e != nil {
				return e
			}
			h := sha256.New()
			_, e = io.Copy(h, &packageReader{ctx, in})
			_ = in.Close()
			if e != nil {
				return e
			}
			fields := strings.Fields(sum)
			if len(fields) == 0 || fields[0] != hex.EncodeToString(h.Sum(nil)) {
				return fmt.Errorf("a different Android expansion file already exists: %s", filepath.Base(file))
			}
		}
	}
	return nil
}
