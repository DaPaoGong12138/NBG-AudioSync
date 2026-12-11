package tools

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"audiolink/internal/config"
	"audiolink/internal/winutil"
)

type Paths struct {
	Adb            string
	AdbVersion     string
	ScrcpyExe      string
	ScrcpyDir      string
	ScrcpyVersion  string
	PrivateExe     string
	PrivateServer  string
}

func Resolve(cfg config.ToolsConfig) (*Paths, error) {
	p := &Paths{}
	if cfg.AdbPath != "" {
		p.Adb = cfg.AdbPath
	} else {
		adb, err := exec.LookPath("adb")
		if err != nil {
			return nil, errors.New("找不到 adb，请确认 Scoop android-clt 已安装并在 PATH 中")
		}
		p.Adb = adb
	}
	if out, err := winutil.RunHidden(p.Adb, "version"); err == nil {
		lines := strings.Split(string(out), "\n")
		if len(lines) > 0 {
			p.AdbVersion = strings.TrimSpace(lines[0])
		}
	}

	var scr string
	if cfg.ScrcpyPath != "" {
		scr = cfg.ScrcpyPath
	} else {
		s, err := exec.LookPath("scrcpy")
		if err != nil {
			return nil, errors.New("找不到 scrcpy，请确认 Scoop scrcpy 已安装并在 PATH 中")
		}
		scr = s
	}
	realExe, realDir := resolveScrcpy(scr)
	p.ScrcpyExe = realExe
	p.ScrcpyDir = realDir
	if out, err := winutil.RunHidden(realExe, "--version"); err == nil {
		line := strings.SplitN(string(out), "\n", 2)[0]
		p.ScrcpyVersion = strings.TrimSpace(line)
	}
	if p.Adb == "" || p.ScrcpyExe == "" {
		return nil, fmt.Errorf("adb 或 scrcpy 解析失败")
	}
	return p, nil
}

func resolveScrcpy(path string) (string, string) {
	path = strings.Trim(path, `"`)
	lower := strings.ToLower(path)
	if strings.Contains(lower, `\shims\`) {
		shimDir := filepath.Dir(path)
		scoopRoot := filepath.Dir(shimDir)
		candidate := filepath.Join(scoopRoot, "apps", "scrcpy", "current", "scrcpy.exe")
		if _, err := os.Stat(candidate); err == nil {
			return candidate, filepath.Dir(candidate)
		}
		if out, err := exec.Command("scoop", "prefix", "scrcpy").Output(); err == nil {
			prefix := strings.TrimSpace(string(out))
			candidate = filepath.Join(prefix, "scrcpy.exe")
			if _, err := os.Stat(candidate); err == nil {
				return candidate, prefix
			}
		}
	}
	return path, filepath.Dir(path)
}

// EnsurePrivateScrcpy copies the resolved scrcpy distribution into
// <dataDir>/runtime/scrcpy so per-app audio routing does not affect other
// scrcpy sessions, and the tested version is frozen.
func EnsurePrivateScrcpy(dataDir string, p *Paths) error {
	destDir := filepath.Join(dataDir, "runtime", "scrcpy")
	marker := filepath.Join(destDir, "version.txt")
	if b, err := os.ReadFile(marker); err == nil && strings.TrimSpace(string(b)) == p.ScrcpyVersion {
		p.PrivateExe = filepath.Join(destDir, "scrcpy.exe")
		p.PrivateServer = filepath.Join(destDir, "scrcpy-server")
		if _, err := os.Stat(p.PrivateExe); err == nil {
			return nil
		}
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(p.ScrcpyDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		src := filepath.Join(p.ScrcpyDir, e.Name())
		dst := filepath.Join(destDir, e.Name())
		if err := copyFile(src, dst); err != nil {
			return err
		}
	}
	_ = os.WriteFile(marker, []byte(p.ScrcpyVersion), 0o644)
	p.PrivateExe = filepath.Join(destDir, "scrcpy.exe")
	p.PrivateServer = filepath.Join(destDir, "scrcpy-server")
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, cpErr := io.Copy(out, in)
	closeErr := out.Close()
	if cpErr != nil {
		return cpErr
	}
	return closeErr
}
