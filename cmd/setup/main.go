//go:build windows

// sixeldoor-setup.exe — one-time Windows dependency installer for sixeldoor.
//
// Fetches and configures yt-dlp, a JS runtime, and (64-bit only) ffmpeg
// and the bgutil PO token provider, all via Go's own net/http + crypto/tls
// — not PowerShell's WebClient, not .NET's ServicePointManager, not the
// OS's own schannel. That matters: a real Windows 7 box hit this project
// hard this session — missing TLS 1.2 at the OS level, PowerShell stuck
// on 2.0, no Universal C Runtime, an untrusted root certificate store —
// and every one of those is a problem in the *target's* environment that
// a tool built with its own self-contained TLS/runtime sidesteps instead
// of needing to work around one hotfix at a time. See update-yt-dlp-
// nightly.ps1's doc comments and the README for the full story.
//
// Scope is intentionally split by architecture:
//   - yt-dlp and a JS runtime are set up on both 32-bit and 64-bit.
//   - ffmpeg and the PO token provider are only auto-installed on 64-bit:
//     no verified, official 32-bit Windows build exists for either the
//     ffmpeg source this project already trusts (BtbN/FFmpeg-Builds) or
//     for Deno (the PO token provider's server needs a real Deno runtime,
//     not the much smaller QuickJS engine 32-bit installs get instead —
//     QuickJS is enough for yt-dlp's own signature-decryption needs, but
//     it isn't a general-purpose JS runtime capable of running a real
//     server application the way Deno is).
//
// This never touches run.sh/run.bat — those may already be hand-edited
// by the sysop, and there's no safe way to merge changes into a script
// this tool didn't write. It prints what to check instead.
package main

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

const is64Bit = runtime.GOARCH == "amd64"

var httpClient = &http.Client{Timeout: 5 * time.Minute}

func main() {
	fmt.Println("sixeldoor-setup: one-time Windows dependency installer")
	fmt.Println("========================================================")
	fmt.Println()

	exePath, err := os.Executable()
	if err != nil {
		fatal("could not determine this program's own location: %v", err)
	}
	dir := filepath.Dir(exePath)
	if err := os.Chdir(dir); err != nil {
		fatal("could not switch to %s: %v", dir, err)
	}
	fmt.Printf("Installing into: %s\n", dir)

	isWin7 := detectWin7()
	arch := "64-bit"
	if !is64Bit {
		arch = "32-bit"
	}
	verLabel := "Windows 8+"
	if isWin7 {
		verLabel = "Windows 7 (or older)"
	}
	fmt.Printf("Detected: %s Windows, %s\n\n", verLabel, arch)

	var failures []string
	step := func(name string, fn func() error) {
		fmt.Printf("-- %s --\n", name)
		if err := fn(); err != nil {
			fmt.Printf("   FAILED: %v\n\n", err)
			failures = append(failures, name)
			return
		}
		fmt.Println()
	}

	step("yt-dlp", func() error { return installYtDlp(dir, isWin7) })

	if is64Bit {
		step("Deno (JS runtime)", func() error { return installDeno(dir) })
		step("ffmpeg", func() error { return installFfmpeg(dir) })
		step("PO token provider", func() error { return installPOTokenProvider(dir) })
	} else {
		step("QuickJS (JS runtime)", func() error { return installQuickJS(dir) })
		fmt.Println("-- ffmpeg --")
		fmt.Println("   Skipped: no verified official 32-bit Windows ffmpeg build source")
		fmt.Println("   (BtbN/FFmpeg-Builds, this project's usual source, dropped 32-bit")
		fmt.Println("   support). Install ffmpeg.exe yourself and place it next to")
		fmt.Println("   sixeldoor.exe — see README's \"Getting a libjxl-enabled ffmpeg\".")
		fmt.Println()
		fmt.Println("-- PO token provider --")
		fmt.Println("   Skipped: its server needs a real Deno runtime, and Deno has no")
		fmt.Println("   32-bit Windows build either. yt-dlp still works without it —")
		fmt.Println("   see README's \"Fixing intermittent HTTP 403 errors\" for what that")
		fmt.Println("   trade-off means in practice.")
		fmt.Println()
	}

	step("yt-dlp.conf", func() error { return writeYtDlpConf(dir, isWin7) })

	fmt.Println("========================================================")
	if len(failures) == 0 {
		fmt.Println("All steps completed.")
	} else {
		fmt.Printf("Done, but %d step(s) failed: %s\n", len(failures), strings.Join(failures, ", "))
		fmt.Println("Everything else that succeeded is still in place — see README for")
		fmt.Println("manual instructions to finish whatever failed above.")
	}
	fmt.Println()
	fmt.Println("This tool never edits run.bat — check it still points PATH at this")
	fmt.Println("directory (so yt-dlp.exe/ffmpeg.exe/deno.exe are found) if you moved")
	fmt.Println("anything, and that SIXELDOOR_HOSTNAME is set for the browser-audio")
	fmt.Println("fallback. See README for details.")
	fmt.Println()
	fmt.Print("Press Enter to exit... ")
	fmt.Scanln()
}

func fatal(format string, args ...any) {
	fmt.Printf("FATAL: "+format+"\n", args...)
	fmt.Print("Press Enter to exit... ")
	fmt.Scanln()
	os.Exit(1)
}

// detectWin7 reports whether the running OS is Windows 7 or older.
// Uses RtlGetVersion, not GetVersionEx: the latter lies about the OS
// version to any process without an application manifest declaring
// compatibility with newer Windows releases, which this binary doesn't
// have. RtlGetVersion is documented to not be subject to that shim.
func detectWin7() bool {
	v := windows.RtlGetVersion()
	if v.MajorVersion < 6 {
		return true
	}
	if v.MajorVersion == 6 && v.MinorVersion <= 1 {
		return true // 6.1 = Windows 7 / Server 2008 R2
	}
	return false
}

// ---------- generic download/extract helpers ----------

type ghAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

type ghRelease struct {
	TagName string    `json:"tag_name"`
	Assets  []ghAsset `json:"assets"`
}

func fetchLatestRelease(apiURL string) (*ghRelease, error) {
	req, err := http.NewRequest("GET", apiURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "sixeldoor-setup")
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("reaching %s: %w", apiURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s returned HTTP %d", apiURL, resp.StatusCode)
	}
	var rel ghRelease
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return nil, fmt.Errorf("parsing release JSON: %w", err)
	}
	return &rel, nil
}

func findAsset(rel *ghRelease, name string) (*ghAsset, error) {
	for i := range rel.Assets {
		if rel.Assets[i].Name == name {
			return &rel.Assets[i], nil
		}
	}
	return nil, fmt.Errorf("no asset named %q in release %s", name, rel.TagName)
}

func downloadToFile(url, dest string) error {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "sixeldoor-setup")
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("downloading %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("%s returned HTTP %d", url, resp.StatusCode)
	}
	tmp := dest + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, resp.Body)
	f.Close()
	if err != nil {
		os.Remove(tmp)
		return fmt.Errorf("writing %s: %w", tmp, err)
	}
	fmt.Printf("   downloaded %d bytes\n", n)
	return os.Rename(tmp, dest)
}

// extractSingleFileFromZip pulls one named entry out of a zip and writes
// it to dest, preserving nothing else about the zip's own layout.
func extractSingleFileFromZip(zipPath, entryName, dest string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, f := range r.File {
		if filepath.Base(f.Name) != entryName {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		defer rc.Close()
		out, err := os.Create(dest)
		if err != nil {
			return err
		}
		defer out.Close()
		if _, err := io.Copy(out, rc); err != nil {
			return err
		}
		return nil
	}
	return fmt.Errorf("no entry named %q found inside zip", entryName)
}

// extractZipTree extracts an entire zip under destDir, preserving its
// internal directory structure.
func extractZipTree(zipPath, destDir string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, f := range r.File {
		target := filepath.Join(destDir, f.Name)
		if !strings.HasPrefix(target, filepath.Clean(destDir)+string(os.PathSeparator)) {
			return fmt.Errorf("zip entry %q escapes destination directory", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.Create(target)
		if err != nil {
			rc.Close()
			return err
		}
		_, err = io.Copy(out, rc)
		rc.Close()
		out.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// ---------- yt-dlp ----------

func installYtDlp(dir string, isWin7 bool) error {
	apiURL := "https://api.github.com/repos/yt-dlp/yt-dlp-nightly-builds/releases/latest"
	assetName := "yt-dlp.exe"
	if isWin7 {
		// See README's Windows 7 section: official yt-dlp requires Python
		// 3.9+, which requires Windows 8+. Confirmed live by tracing the
		// actual Windows Update manifests that this is a genuine upstream
		// drop, not a missing hotfix — neither KB2999226 nor KB2533623
		// provides the specific API set Python 3.9+ needs on Windows 7.
		apiURL = "https://api.github.com/repos/nicolaasjan/yt-dlp/releases/latest"
		if is64Bit {
			assetName = "yt-dlp_win7.exe"
		} else {
			assetName = "yt-dlp_x86_win7.exe"
		}
	} else if !is64Bit {
		assetName = "yt-dlp_x86.exe"
	}

	fmt.Printf("   source: %s (asset: %s)\n", apiURL, assetName)
	rel, err := fetchLatestRelease(apiURL)
	if err != nil {
		return err
	}
	asset, err := findAsset(rel, assetName)
	if err != nil {
		return err
	}
	dest := filepath.Join(dir, "yt-dlp.exe")
	if err := downloadToFile(asset.BrowserDownloadURL, dest); err != nil {
		return err
	}
	out, err := exec.Command(dest, "--version").Output()
	if err != nil {
		return fmt.Errorf("downloaded yt-dlp.exe won't run (%w) — left in place at %s for inspection", err, dest)
	}
	fmt.Printf("   installed yt-dlp %s\n", strings.TrimSpace(string(out)))
	return nil
}

// ---------- JS runtimes ----------

func installDeno(dir string) error {
	rel, err := fetchLatestRelease("https://api.github.com/repos/denoland/deno/releases/latest")
	if err != nil {
		return err
	}
	asset, err := findAsset(rel, "deno-x86_64-pc-windows-msvc.zip")
	if err != nil {
		return err
	}
	zipPath := filepath.Join(dir, "deno.zip")
	if err := downloadToFile(asset.BrowserDownloadURL, zipPath); err != nil {
		return err
	}
	defer os.Remove(zipPath)
	dest := filepath.Join(dir, "deno.exe")
	if err := extractSingleFileFromZip(zipPath, "deno.exe", dest); err != nil {
		return err
	}
	out, err := exec.Command(dest, "--version").Output()
	if err != nil {
		return fmt.Errorf("downloaded deno.exe won't run: %w", err)
	}
	fmt.Printf("   installed %s\n", strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0]))
	return nil
}

func installQuickJS(dir string) error {
	rel, err := fetchLatestRelease("https://api.github.com/repos/quickjs-ng/quickjs/releases/latest")
	if err != nil {
		return err
	}
	asset, err := findAsset(rel, "qjs-windows-x86.exe")
	if err != nil {
		return err
	}
	dest := filepath.Join(dir, "qjs-windows-x86.exe")
	if err := downloadToFile(asset.BrowserDownloadURL, dest); err != nil {
		return err
	}
	// Not run with --version here: QuickJS-NG's qjs.exe only depends on
	// KERNEL32.dll/msvcrt.dll (verified against a real download during
	// development), so there's no equivalent legacy-Windows risk worth
	// double-checking the way yt-dlp/deno warrant it.
	fmt.Printf("   installed %s\n", filepath.Base(dest))
	return nil
}

// ---------- ffmpeg (64-bit only) ----------

func installFfmpeg(dir string) error {
	rel, err := fetchLatestRelease("https://api.github.com/repos/BtbN/FFmpeg-Builds/releases/latest")
	if err != nil {
		return err
	}
	asset, err := findAsset(rel, "ffmpeg-master-latest-win64-gpl.zip")
	if err != nil {
		return err
	}
	zipPath := filepath.Join(dir, "ffmpeg.zip")
	if err := downloadToFile(asset.BrowserDownloadURL, zipPath); err != nil {
		return err
	}
	defer os.Remove(zipPath)
	dest := filepath.Join(dir, "ffmpeg.exe")
	if err := extractSingleFileFromZip(zipPath, "ffmpeg.exe", dest); err != nil {
		return err
	}
	out, err := exec.Command(dest, "-version").Output()
	if err != nil {
		return fmt.Errorf("downloaded ffmpeg.exe won't run: %w", err)
	}
	firstLine := strings.SplitN(string(out), "\n", 2)[0]
	fmt.Printf("   installed %s\n", firstLine)
	if hasEncoder(dest, "libjxl") {
		fmt.Println("   libjxl encoder confirmed present")
	} else {
		fmt.Println("   note: libjxl encoder not detected in this build — sixel fallback will be used")
	}
	return nil
}

func hasEncoder(ffmpegPath, name string) bool {
	out, err := exec.Command(ffmpegPath, "-hide_banner", "-encoders").Output()
	if err != nil {
		return false
	}
	return strings.Contains(string(out), name)
}

// ---------- PO token provider (64-bit only) ----------

func installPOTokenProvider(dir string) error {
	pluginDir := filepath.Join(dir, "yt-dlp-plugins", "bgutil-ytdlp-pot-provider")
	if err := installPOTokenPlugin(dir, pluginDir); err != nil {
		return fmt.Errorf("plugin: %w", err)
	}
	serverDir, err := installPOTokenServer(dir)
	if err != nil {
		return fmt.Errorf("server: %w", err)
	}
	if err := startPOTokenServer(dir, serverDir); err != nil {
		return fmt.Errorf("starting server: %w", err)
	}
	if err := registerPOTokenServerStartup(dir, serverDir); err != nil {
		return fmt.Errorf("registering startup: %w", err)
	}
	return nil
}

func installPOTokenPlugin(dir, pluginDir string) error {
	rel, err := fetchLatestRelease("https://api.github.com/repos/Brainicism/bgutil-ytdlp-pot-provider/releases/latest")
	if err != nil {
		return err
	}
	asset, err := findAsset(rel, "bgutil-ytdlp-pot-provider.zip")
	if err != nil {
		return err
	}
	zipPath := filepath.Join(dir, "pot-plugin.zip")
	if err := downloadToFile(asset.BrowserDownloadURL, zipPath); err != nil {
		return err
	}
	defer os.Remove(zipPath)
	if err := os.MkdirAll(pluginDir, 0755); err != nil {
		return err
	}
	// yt-dlp's own documented portable-install layout: the zip's own
	// top-level entry is already "yt_dlp_plugins/...", which needs to
	// land directly under <yt-dlp.exe's dir>/yt-dlp-plugins/<any name>/.
	if err := extractZipTree(zipPath, pluginDir); err != nil {
		return err
	}
	fmt.Printf("   plugin installed under %s\n", pluginDir)
	return nil
}

func installPOTokenServer(dir string) (string, error) {
	zipPath := filepath.Join(dir, "pot-server-src.zip")
	const url = "https://github.com/Brainicism/bgutil-ytdlp-pot-provider/archive/refs/heads/master.zip"
	if err := downloadToFile(url, zipPath); err != nil {
		return "", err
	}
	defer os.Remove(zipPath)

	extractDir := filepath.Join(dir, "bgutil-pot-server-src")
	os.RemoveAll(extractDir) // clean re-extract if this ever runs twice
	if err := extractZipTree(zipPath, extractDir); err != nil {
		return "", err
	}

	// GitHub's archive zip wraps everything in a single top-level
	// "<repo>-<branch>/" folder — find it rather than hardcoding the name,
	// since GitHub's exact naming (master vs main, casing) isn't something
	// worth re-verifying by hand every time this runs.
	entries, err := os.ReadDir(extractDir)
	if err != nil || len(entries) != 1 || !entries[0].IsDir() {
		return "", fmt.Errorf("unexpected archive layout under %s", extractDir)
	}
	repoRoot := filepath.Join(extractDir, entries[0].Name())

	serverDir := filepath.Join(dir, "bgutil-pot-server")
	os.RemoveAll(serverDir)
	if err := os.Rename(filepath.Join(repoRoot, "server"), serverDir); err != nil {
		return "", fmt.Errorf("moving server/ into place: %w", err)
	}
	os.RemoveAll(extractDir)

	denoPath := filepath.Join(dir, "deno.exe")
	cmd := exec.Command(denoPath, "install")
	cmd.Dir = serverDir
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("deno install failed: %w\n%s", err, out)
	}
	fmt.Printf("   server source installed under %s\n", serverDir)
	return serverDir, nil
}

func startPOTokenServer(dir, serverDir string) error {
	denoPath := filepath.Join(dir, "deno.exe")
	cmd := exec.Command(denoPath, "run", "-A", "src/main.ts")
	cmd.Dir = serverDir
	// Detached: this process should keep running after sixeldoor-setup
	// itself exits. No stdout/stderr wiring needed — the startup .bat
	// this also registers is what a sysop would check logs/behavior
	// against on future boots; this first launch is just to make it
	// usable immediately without requiring a reboot.
	if err := cmd.Start(); err != nil {
		return err
	}
	// Give it a moment, then do a quick reachability check rather than
	// trusting Start() succeeding (that only means the process launched,
	// not that its own HTTP listener came up).
	time.Sleep(1500 * time.Millisecond)
	resp, err := httpClient.Get("http://127.0.0.1:4416/ping")
	if err != nil {
		return fmt.Errorf("started, but not answering on :4416 yet (%v) — check manually once other setup finishes", err)
	}
	resp.Body.Close()
	fmt.Println("   running now, answering on http://127.0.0.1:4416/")
	return nil
}

// registerPOTokenServerStartup drops a .bat launcher into the current
// user's Startup folder so the token server survives a reboot. Deliberately
// a .bat, not a .lnk shortcut: Windows runs either one placed in Startup,
// and a .bat is a plain text file this program can just write directly —
// no COM/shell-link interop dependency needed for something this simple.
func registerPOTokenServerStartup(dir, serverDir string) error {
	startupDir := filepath.Join(os.Getenv("APPDATA"), `Microsoft\Windows\Start Menu\Programs\Startup`)
	if _, err := os.Stat(startupDir); err != nil {
		return fmt.Errorf("Startup folder not found at %s: %w", startupDir, err)
	}
	batPath := filepath.Join(startupDir, "sixeldoor-pot-token-server.bat")
	content := fmt.Sprintf("@echo off\r\ncd /d \"%s\"\r\nstart \"\" /min \"%s\" run -A src\\main.ts\r\n",
		serverDir, filepath.Join(dir, "deno.exe"))
	if err := os.WriteFile(batPath, []byte(content), 0644); err != nil {
		return err
	}
	fmt.Printf("   will auto-start on login (%s)\n", batPath)
	return nil
}

// ---------- yt-dlp.conf ----------

// writeYtDlpConf never overwrites an existing file — a sysop may have
// already hand-customized it, and there's no safe way to merge into a
// config file this tool didn't write. It only creates one if none exists.
func writeYtDlpConf(dir string, isWin7 bool) error {
	confPath := filepath.Join(dir, "yt-dlp.conf")
	if _, err := os.Stat(confPath); err == nil {
		fmt.Printf("   %s already exists, leaving it alone\n", confPath)
		fmt.Println("   (if audio/video fail after this setup, check it against README's")
		fmt.Println("   Windows 7 section for what a fresh one would normally contain)")
		return nil
	}

	var lines []string
	if !is64Bit {
		qjsPath := filepath.Join(dir, "qjs-windows-x86.exe")
		lines = append(lines, fmt.Sprintf(`--js-runtimes "quickjs:%s"`, qjsPath))
	}
	if isWin7 {
		// Confirmed live: on a real Windows 7 box, yt-dlp's default player
		// client selection served a format whose container layout can't be
		// parsed by ffmpeg reading it through a live (non-seekable) pipe —
		// works fine reading the identical file from disk, fails every time
		// through the pipe this door actually needs. Forcing android+web
		// avoids that; see README's Windows 7 section for the full story.
		lines = append(lines, `--extractor-args "youtube:player_client=android,web"`)
	}
	if len(lines) == 0 {
		fmt.Println("   nothing needed for this configuration, not creating one")
		return nil
	}
	content := strings.Join(lines, "\r\n") + "\r\n"
	if err := os.WriteFile(confPath, []byte(content), 0644); err != nil {
		return err
	}
	fmt.Printf("   wrote %s:\n", confPath)
	for _, l := range lines {
		fmt.Printf("     %s\n", l)
	}
	return nil
}
