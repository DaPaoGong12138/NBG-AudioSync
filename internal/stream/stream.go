package stream

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"audiolink/internal/logging"
	"audiolink/internal/winutil"
)

type Options struct {
	ScrcpyExe     string
	ScrcpyServer  string
	Adb           string
	LogDir        string
	AudioBufferMs int
}

type LaneStatus struct {
	Kind      string `json:"kind"`
	State     string `json:"state"`
	PID       int    `json:"pid"`
	StartedAt string `json:"startedAt,omitempty"`
	LastError string `json:"lastError,omitempty"`
}

type laneProc struct {
	kind      string
	source    string
	cmd       *exec.Cmd
	pid       int
	state     string
	lastErr   string
	started   time.Time
	logFile   *os.File
	attempts  int
	gen       int
}

type deviceStream struct {
	mu       sync.Mutex
	deviceID string
	serial   string
	sdk      int
	desired  bool
	stopping bool
	lanes    map[string]*laneProc
}

type Manager struct {
	mu      sync.Mutex
	opts    Options
	log     *logging.Logger
	streams map[string]*deviceStream
}

func New(opts Options, log *logging.Logger) *Manager {
	_ = os.MkdirAll(opts.LogDir, 0o755)
	return &Manager{opts: opts, log: log, streams: make(map[string]*deviceStream)}
}

func sourceFor(sdk int) (primary, secondary string) {
	if sdk >= 33 {
		return "playback", "output"
	}
	return "voice-call-downlink", "output"
}

func (m *Manager) Start(deviceID, serial string, sdk int) {
	m.mu.Lock()
	s, ok := m.streams[deviceID]
	if !ok {
		s = &deviceStream{
			deviceID: deviceID,
			serial:   serial,
			sdk:      sdk,
			lanes:    make(map[string]*laneProc),
		}
		m.streams[deviceID] = s
	}
	m.mu.Unlock()

	s.mu.Lock()
	s.serial = serial
	s.sdk = sdk
	s.desired = true
	s.stopping = false
	pending := make([]string, 0, 2)
	for _, kind := range m.sources(sdk) {
		l := s.lanes[kind]
		if l == nil || l.state != "running" && l.state != "starting" {
			pending = append(pending, kind)
		}
	}
	s.mu.Unlock()

	go func() {
		for i, kind := range pending {
			if i > 0 {
				time.Sleep(600 * time.Millisecond)
			}
			m.startLane(s, kind)
		}
	}()
}

func (m *Manager) sources(sdk int) []string {
	a, b := sourceFor(sdk)
	return []string{a, b}
}

func (m *Manager) startLane(s *deviceStream, kind string) {
	s.mu.Lock()
	if !s.desired || s.stopping {
		s.mu.Unlock()
		return
	}
	old := s.lanes[kind]
	if old != nil && (old.state == "running" || old.state == "starting") {
		s.mu.Unlock()
		return
	}
	attempts := 0
	if old != nil {
		attempts = old.attempts
	}
	s.mu.Unlock()

	source := kind
	args := []string{
		"-s", s.serial,
		"--no-video",
		"--no-window",
		"--audio-source=" + source,
		fmt.Sprintf("--audio-buffer=%d", m.opts.AudioBufferMs),
	}
	logPath := filepath.Join(m.opts.LogDir, s.deviceID+"-"+kind+".log")
	lf, _ := os.Create(logPath)
	cmd := exec.Command(m.opts.ScrcpyExe, args...)
	env := os.Environ()
	if m.opts.Adb != "" {
		env = append(env, "ADB="+m.opts.Adb)
	}
	if m.opts.ScrcpyServer != "" {
		env = append(env, "SCRCPY_SERVER_PATH="+m.opts.ScrcpyServer)
	}
	cmd.Env = env
	if lf != nil {
		cmd.Stdout = lf
		cmd.Stderr = lf
	}
	winutil.Hide(cmd)
	if err := cmd.Start(); err != nil {
		if lf != nil {
			_ = lf.Close()
		}
		s.mu.Lock()
		s.lanes[kind] = &laneProc{kind: kind, source: source, state: "failed", lastErr: err.Error(), attempts: attempts + 1}
		s.mu.Unlock()
		m.log.Errorf("%s %s 启动失败: %v", s.deviceID, kind, err)
		m.scheduleRestart(s, kind)
		return
	}

	l := &laneProc{
		kind:     kind,
		source:   source,
		cmd:      cmd,
		pid:      cmd.Process.Pid,
		state:    "running",
		started:  time.Now(),
		logFile:  lf,
		attempts: attempts,
	}
	s.mu.Lock()
	s.lanes[kind] = l
	s.mu.Unlock()
	m.log.Infof("%s %s 已启动 pid=%d", s.deviceID, kind, l.pid)

	go m.waitLane(s, l)
}

func (m *Manager) waitLane(s *deviceStream, l *laneProc) {
	err := l.cmd.Wait()
	if l.logFile != nil {
		_ = l.logFile.Close()
	}
	ran := time.Since(l.started)
	msg := ""
	if err != nil {
		msg = err.Error()
	}

	s.mu.Lock()
	if cur := s.lanes[l.kind]; cur == l {
		l.state = "exited"
		l.lastErr = msg
		if ran > 15*time.Second {
			l.attempts = 0
		}
	}
	desired := s.desired
	stopping := s.stopping
	s.mu.Unlock()

	if msg != "" {
		m.log.Warnf("%s %s 退出: %s", s.deviceID, l.kind, msg)
	}
	if desired && !stopping {
		m.scheduleRestart(s, l.kind)
	}
}

func (m *Manager) scheduleRestart(s *deviceStream, kind string) {
	s.mu.Lock()
	if !s.desired || s.stopping {
		s.mu.Unlock()
		return
	}
	l := s.lanes[kind]
	if l == nil {
		l = &laneProc{kind: kind}
		s.lanes[kind] = l
	}
	l.attempts++
	attempts := l.attempts
	s.mu.Unlock()

	if attempts > 6 {
		s.mu.Lock()
		if cur := s.lanes[kind]; cur != nil {
			cur.state = "failed"
		}
		s.mu.Unlock()
		m.log.Errorf("%s %s 多次重启失败，停止自动重试", s.deviceID, kind)
		return
	}
	delay := time.Duration(1<<uint(attempts-1)) * time.Second
	if delay > 30*time.Second {
		delay = 30 * time.Second
	}
	m.log.Warnf("%s %s 将在 %s 后重启（第 %d 次）", s.deviceID, kind, delay, attempts)
	go func() {
		time.Sleep(delay)
		m.startLane(s, kind)
	}()
}

func (m *Manager) Stop(deviceID string) {
	m.mu.Lock()
	s, ok := m.streams[deviceID]
	if ok {
		delete(m.streams, deviceID)
	}
	m.mu.Unlock()
	if !ok {
		return
	}
	s.mu.Lock()
	s.desired = false
	s.stopping = true
	lanes := make([]*laneProc, 0, len(s.lanes))
	for _, l := range s.lanes {
		lanes = append(lanes, l)
	}
	s.mu.Unlock()

	for _, l := range lanes {
		if l.cmd != nil && l.cmd.Process != nil {
			_ = l.cmd.Process.Kill()
		}
	}
	s.mu.Lock()
	for _, l := range s.lanes {
		l.state = "stopped"
	}
	s.mu.Unlock()
	m.log.Infof("%s 已停止同步", deviceID)
}

func (m *Manager) StopAll() {
	m.mu.Lock()
	ids := make([]string, 0, len(m.streams))
	for id := range m.streams {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.Stop(id)
	}
}

func (m *Manager) Status(deviceID string) []LaneStatus {
	m.mu.Lock()
	s := m.streams[deviceID]
	m.mu.Unlock()
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]LaneStatus, 0, len(s.lanes))
	order := m.sources(s.sdk)
	for _, kind := range order {
		if l, ok := s.lanes[kind]; ok {
			out = append(out, LaneStatus{
				Kind:      l.kind,
				State:     l.state,
				PID:       l.pid,
				StartedAt: l.started.Format("15:04:05"),
				LastError: l.lastErr,
			})
		}
	}
	return out
}

func (m *Manager) PIDs(deviceID string) []int {
	m.mu.Lock()
	s := m.streams[deviceID]
	m.mu.Unlock()
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var pids []int
	for _, l := range s.lanes {
		if l.pid > 0 && l.state == "running" {
			pids = append(pids, l.pid)
		}
	}
	return pids
}

func (m *Manager) AllPIDs() []int {
	m.mu.Lock()
	ids := make([]string, 0, len(m.streams))
	for id := range m.streams {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	var out []int
	for _, id := range ids {
		out = append(out, m.PIDs(id)...)
	}
	return out
}

func (m *Manager) IsDesired(deviceID string) bool {
	m.mu.Lock()
	s := m.streams[deviceID]
	m.mu.Unlock()
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.desired
}
