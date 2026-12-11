package audio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"audiolink/internal/logging"
	"audiolink/internal/winutil"
)

type Device struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	IsDefault bool   `json:"isDefault"`
}

type Manager struct {
	mu        sync.Mutex
	python    string
	helper    string
	log       *logging.Logger
	devices   []Device
	defaultID string
	lastErr   string
	available bool
}

func New(python, helper string, log *logging.Logger) *Manager {
	m := &Manager{python: python, helper: helper, log: log}
	m.available = python != "" && helper != ""
	if _, err := os.Stat(python); err != nil {
		m.available = false
	}
	if _, err := os.Stat(helper); err != nil {
		m.available = false
	}
	if !m.available {
		m.lastErr = "音频助手未安装（需要 Python venv + audiorouter_helper.py）"
	}
	return m
}

func (m *Manager) Available() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.available
}

func (m *Manager) Devices() []Device {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Device, len(m.devices))
	copy(out, m.devices)
	return out
}

func (m *Manager) DefaultID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.defaultID
}

func (m *Manager) LastError() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastErr
}

func (m *Manager) run(args ...string) ([]byte, error) {
	if !m.Available() {
		return nil, errors.New(m.LastError())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, m.python, append([]string{m.helper}, args...)...)
	cmd.Env = append(os.Environ(), "PYTHONIOENCODING=utf-8", "PYTHONUTF8=1")
	winutil.Hide(cmd)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() == context.DeadlineExceeded {
		return out, errors.New("音频助手超时")
	}
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(string(out))
		}
		if msg == "" {
			msg = err.Error()
		}
		return out, errors.New(msg)
	}
	return out, nil
}

func (m *Manager) Refresh() error {
	out, err := m.run("list")
	if err != nil {
		m.setErr(err)
		return err
	}
	var resp struct {
		OK        bool     `json:"ok"`
		Devices   []Device `json:"devices"`
		DefaultID string   `json:"defaultId"`
		Error     string   `json:"error"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		m.setErr(err)
		return err
	}
	if !resp.OK {
		err := errors.New(firstNonEmpty(resp.Error, "音频设备枚举失败"))
		m.setErr(err)
		return err
	}
	m.mu.Lock()
	m.devices = resp.Devices
	m.defaultID = resp.DefaultID
	m.lastErr = ""
	m.available = true
	m.mu.Unlock()
	return nil
}

func (m *Manager) SetVolume(pids []int, volume int, muted bool) error {
	if len(pids) == 0 {
		return nil
	}
	if !m.Available() {
		return errors.New(m.LastError())
	}
	mute := 0
	if muted {
		mute = 1
	}
	out, err := m.run("set-volume",
		"--pids", joinInts(pids),
		"--volume", fmt.Sprintf("%d", volume),
		"--muted", fmt.Sprintf("%d", mute))
	if err != nil {
		m.setErr(err)
		return err
	}
	var resp struct {
		OK      bool     `json:"ok"`
		Applied []int    `json:"applied"`
		Missing []int    `json:"missing"`
		Errors  []string `json:"errors"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		m.setErr(err)
		return err
	}
	if !resp.OK {
		err := errors.New(firstNonEmpty(strings.Join(resp.Errors, "; "), "音量设置失败"))
		m.setErr(err)
		return err
	}
	if len(resp.Applied) == 0 && len(resp.Missing) > 0 {
		err := fmt.Errorf("暂未找到音频会话（PID %s）", joinInts(resp.Missing))
		m.setErr(err)
		return err
	}
	return nil
}

func (m *Manager) Route(pids []int, deviceID string) error {
	if len(pids) == 0 || deviceID == "" {
		return nil
	}
	if !m.Available() {
		return errors.New(m.LastError())
	}
	out, err := m.run("route", "--pids", joinInts(pids), "--device", deviceID)
	if err != nil {
		m.setErr(err)
		return err
	}
	var resp struct {
		OK      bool `json:"ok"`
		Results map[string]struct {
			OK      bool   `json:"ok"`
			Message string `json:"message"`
		} `json:"results"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		m.setErr(err)
		return err
	}
	if !resp.OK {
		var msgs []string
		for pid, r := range resp.Results {
			if !r.OK {
				msgs = append(msgs, "PID "+pid+": "+firstNonEmpty(r.Message, "失败"))
			}
		}
		err := errors.New(firstNonEmpty(strings.Join(msgs, "; "), "输出路由失败"))
		m.setErr(err)
		return err
	}
	m.mu.Lock()
	m.lastErr = ""
	m.mu.Unlock()
	return nil
}

func (m *Manager) Clear(pids []int) error {
	if len(pids) == 0 {
		return nil
	}
	if !m.Available() {
		return errors.New(m.LastError())
	}
	out, err := m.run("clear", "--pids", joinInts(pids))
	if err != nil {
		m.setErr(err)
		return err
	}
	var resp struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		m.setErr(err)
		return err
	}
	if !resp.OK {
		err := errors.New("清除输出路由失败")
		m.setErr(err)
		return err
	}
	return nil
}

func (m *Manager) setErr(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		m.lastErr = err.Error()
	}
}

func joinInts(v []int) string {
	parts := make([]string, len(v))
	for i, n := range v {
		parts[i] = fmt.Sprintf("%d", n)
	}
	return strings.Join(parts, ",")
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
