package app

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"audiolink/internal/audio"
	"audiolink/internal/config"
	"audiolink/internal/discovery"
	"audiolink/internal/logging"
	"audiolink/internal/stream"
	"audiolink/internal/tools"
	"audiolink/internal/winutil"
)

type Device struct {
	ID               string              `json:"id"`
	HardwareKey      string              `json:"hardwareKey,omitempty"`
	Label            string              `json:"label"`
	Model            string              `json:"model"`
	Brand            string              `json:"brand"`
	AndroidVersion   string              `json:"androidVersion"`
	SDK              int                 `json:"sdk"`
	IP               string              `json:"ip"`
	Serial           string              `json:"serial"`
	MDNSName         string              `json:"mdnsName,omitempty"`
	Status           string              `json:"status"`
	Paired           bool                `json:"paired"`
	Supported        bool                `json:"supported"`
	DesiredSync      bool                `json:"desiredSync"`
	SyncState        string              `json:"syncState"`
	Lanes            []stream.LaneStatus `json:"lanes"`
	Volume           int                 `json:"volume"`
	Muted            bool                `json:"muted"`
	PairingEndpoints []string            `json:"pairingEndpoints,omitempty"`
	Warnings         []string            `json:"warnings,omitempty"`
	LastSeen         time.Time           `json:"lastSeen"`
}

type PairingEndpoint struct {
	Endpoint string `json:"endpoint"`
	IP       string `json:"ip"`
	Serial   string `json:"serial"`
}

type App struct {
	mu       sync.RWMutex
	cfg      *config.Config
	cfgPath  string
	dataDir  string
	log      *logging.Logger
	paths    *tools.Paths
	streams  *stream.Manager
	audio    *audio.Manager
	devices  map[string]*Device
	order    []string
	pairing  []PairingEndpoint
	lastScan time.Time
	lastStateAt time.Time
	startedAt   time.Time
	scanTrigger chan struct{}
	quit        chan struct{}
	quitOnce    sync.Once
	audioWarn     string
	pendingLabels map[string]string
	lastSave      time.Time
	emptyScans    int
	adbRecovered  bool
}

func New(cfgPath, dataDir string, cfg *config.Config, log *logging.Logger, paths *tools.Paths) *App {
	exe := paths.ScrcpyExe
	server := filepath.Join(paths.ScrcpyDir, "scrcpy-server")
	if paths.PrivateExe != "" {
		if _, err := os.Stat(paths.PrivateExe); err == nil {
			exe = paths.PrivateExe
			server = paths.PrivateServer
		}
	}
	streams := stream.New(stream.Options{
		ScrcpyExe:     exe,
		ScrcpyServer:  server,
		Adb:           paths.Adb,
		LogDir:        filepath.Join(dataDir, "logs"),
		AudioBufferMs: cfg.Audio.AudioBufferMs,
	}, log)

	python := cfg.Tools.PythonPath
	if python == "" {
		python = filepath.Join(dataDir, "runtime", "audiorouter-venv", "Scripts", "python.exe")
	}
	helper := cfg.Tools.HelperPath
	if helper == "" {
		helper = filepath.Join(dataDir, "runtime", "audiorouter_helper.py")
	}
	audioMgr := audio.New(python, helper, log)

	a := &App{
		cfg:         cfg,
		cfgPath:     cfgPath,
		dataDir:     dataDir,
		log:         log,
		paths:       paths,
		streams:     streams,
		audio:       audioMgr,
		devices:     make(map[string]*Device),
		scanTrigger:   make(chan struct{}, 1),
		quit:          make(chan struct{}),
		startedAt:     time.Now(),
		pendingLabels: make(map[string]string),
	}
	// Show persisted devices as offline until discovery catches up.
	for _, cd := range cfg.Devices {
		if cd.ID == "" {
			continue
		}
		a.devices[cd.ID] = &Device{
			ID:          cd.ID,
			HardwareKey: cd.HardwareKey,
			Label:       cd.Label,
			IP:          cd.LastIP,
			Serial:      cd.LastSerial,
			Status:      "offline",
			Paired:      cd.HardwareKey != "",
			DesiredSync: cd.DesiredSync,
			SyncState:   "offline",
			Volume:      cd.Volume,
			Muted:       cd.Muted,
			LastSeen:    cd.LastSeenAt,
		}
		a.order = append(a.order, cd.ID)
	}
	return a
}

func (a *App) Done() <-chan struct{} { return a.quit }

func (a *App) Run() {
	a.log.Infof("AudioLink 启动，adb=%s scrcpy=%s", a.paths.Adb, a.paths.ScrcpyExe)
	a.cleanupStaleConfig()
	go a.scanLoop()
	go a.audioLoop()
}

func (a *App) cleanupStaleConfig() {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.cfg.Devices[:0]
	removed := 0
	for _, d := range a.cfg.Devices {
		if strings.Contains(d.HardwareKey, ":") || (d.HardwareKey != "" && d.HardwareKey == d.LastSerial) {
			removed++
			continue
		}
		out = append(out, d)
	}
	a.cfg.Devices = out
	if removed > 0 {
		a.log.Infof("清理 %d 条无效设备记录", removed)
		a.saveConfigLocked()
	}
}

func (a *App) scanLoop() {
	for {
		interval := time.Duration(a.cfg.Discovery.IntervalMs) * time.Millisecond
		a.mu.RLock()
		idle := time.Since(a.lastStateAt) > 12*time.Second
		desired := false
		for _, d := range a.devices {
			if d.DesiredSync {
				desired = true
				break
			}
		}
		a.mu.RUnlock()
		if idle && !desired {
			interval = time.Duration(a.cfg.Discovery.IdleIntervalMs) * time.Millisecond
		}
		_ = a.scanOnce()
		a.mu.Lock()
		if time.Since(a.lastSave) > 30*time.Second {
			a.saveConfigLocked()
			a.lastSave = time.Now()
		}
		needRecover := a.emptyScans >= 3 && !a.adbRecovered && len(a.cfg.Devices) > 0
		if needRecover {
			a.adbRecovered = true
			a.emptyScans = 0
		}
		a.mu.Unlock()

		if needRecover {
			a.log.Warnf("连续 3 次未发现任何设备，重启 adb server 以恢复 mDNS 发现")
			if err := discovery.RestartADB(a.paths.Adb, 8*time.Second); err != nil {
				a.log.Errorf("重启 adb server 失败: %v", err)
			} else {
				a.log.Infof("adb server 已重启，重新扫描设备")
			}
			time.Sleep(1 * time.Second)
			continue
		}

		select {
		case <-a.quit:
			return
		case <-time.After(interval):
		case <-a.scanTrigger:
		}
	}
}

func (a *App) audioLoop() {
	if err := a.audio.Refresh(); err != nil {
		a.log.Warnf("音频助手不可用: %v", err)
	}
	devT := time.NewTicker(15 * time.Second)
	volT := time.NewTicker(5 * time.Second)
	defer devT.Stop()
	defer volT.Stop()
	for {
		select {
		case <-a.quit:
			return
		case <-devT.C:
			if err := a.audio.Refresh(); err != nil {
				a.log.Debugf("刷新音频设备失败: %v", err)
			}
		case <-volT.C:
			a.reconcileVolumes()
		}
	}
}

func (a *App) reconcileVolumes() {
	type item struct {
		id    string
		pids  []int
		vol   int
		muted bool
	}
	var items []item
	a.mu.RLock()
	for id, d := range a.devices {
		if !d.DesiredSync || d.Status != "online" {
			continue
		}
		pids := a.streams.PIDs(id)
		if len(pids) > 0 {
			items = append(items, item{id: id, pids: pids, vol: d.Volume, muted: d.Muted})
		}
	}
	a.mu.RUnlock()
	for _, it := range items {
		if err := a.audio.SetVolume(it.pids, it.vol, it.muted); err != nil {
			a.log.Debugf("对账音量 %s 失败: %v", it.id, err)
		}
	}
}

func (a *App) scanOnce() error {
	services, err := discovery.MDNS(a.paths.Adb, 4*time.Second)
	if err != nil {
		a.log.Warnf("mDNS 扫描失败: %v", err)
	}
	adbDevs, _ := discovery.Devices(a.paths.Adb, 4*time.Second)

	hasTCPIP := false
	for _, d := range adbDevs {
		if d.State == "device" && strings.Contains(d.Serial, ":") {
			hasTCPIP = true
			break
		}
	}
	a.mu.Lock()
	if len(services) == 0 && !hasTCPIP {
		a.emptyScans++
	} else {
		a.emptyScans = 0
		a.adbRecovered = false
	}
	a.mu.Unlock()

	// Group mDNS services by serial prefix, with IP as fallback.
	type entry struct {
		serial   string
		ip       string
		name     string
		connect  []discovery.Service
		pairing  []discovery.Service
	}
	entries := map[string]*entry{}
	keyFor := func(s discovery.Service) string {
		if s.Serial != "" {
			return "serial:" + s.Serial
		}
		return "ip:" + s.IP
	}
	for _, s := range services {
		k := keyFor(s)
		e := entries[k]
		if e == nil {
			e = &entry{serial: s.Serial, ip: s.IP, name: s.Name}
			entries[k] = e
		}
		if e.ip == "" {
			e.ip = s.IP
		}
		if e.name == "" {
			e.name = s.Name
		}
		if s.Kind == "connect" {
			e.connect = append(e.connect, s)
		} else {
			e.pairing = append(e.pairing, s)
		}
	}

	// Try to connect candidates that are not connected yet (rate limited).
	connected := func(addr string) bool {
		for _, d := range adbDevs {
			if d.Serial == addr && d.State == "device" {
				return true
			}
		}
		return false
	}
	for _, e := range entries {
		if len(e.connect) == 0 {
			continue
		}
		already := false
		for _, s := range e.connect {
			if connected(s.Addr) {
				already = true
				break
			}
		}
		if already || !a.shouldTryConnect(e.ip) {
			continue
		}
		for _, s := range e.connect {
			out, err := discovery.Connect(a.paths.Adb, s.Addr, 3*time.Second)
			a.markConnect(e.ip)
			if err == nil && strings.Contains(strings.ToLower(out), "connected to") {
				a.log.Infof("已连接 %s", s.Addr)
				break
			}
			a.log.Debugf("连接 %s 失败: %v %s", s.Addr, err, strings.TrimSpace(out))
		}
		if devs, err := discovery.Devices(a.paths.Adb, 4*time.Second); err == nil {
			adbDevs = devs
		}
	}

	next := map[string]*Device{}
	pairingList := []PairingEndpoint{}

	// Pairing endpoints visible for the UI.
	for _, e := range entries {
		for _, p := range e.pairing {
			pairingList = append(pairingList, PairingEndpoint{Endpoint: p.Addr, IP: p.IP, Serial: e.serial})
		}
	}

	// Connected wireless devices first.
	seenSerial := map[string]bool{}
	for _, ad := range adbDevs {
		if ad.State != "device" || !strings.Contains(ad.Serial, ":") {
			continue
		}
		seenSerial[ad.Serial] = true
		ip := serialIP(ad.Serial)
		props := discovery.Props(a.paths.Adb, ad.Serial, 4*time.Second)
		d := deviceFromProps(ad.Serial, ip, props)
		d.Status = "online"
		d.Paired = true
		d.SDK = sdkFromProps(props)
		d.Supported = d.SDK >= 30
		if d.SDK == 0 {
			d.Supported = true
		}
		// mDNS name/pairing endpoints for this IP
		for _, e := range entries {
			if e.ip == ip {
				d.MDNSName = e.name
				for _, p := range e.pairing {
					d.PairingEndpoints = append(d.PairingEndpoints, p.Addr)
				}
			}
		}
		a.mergeConfig(d)
		next[d.ID] = d
	}

	// mDNS entries that are not connected.
	for _, e := range entries {
		if len(e.connect) == 0 {
			continue
		}
		addr := e.connect[0].Addr
		isConnected := false
		for _, s := range e.connect {
			if seenSerial[s.Addr] {
				isConnected = true
				break
			}
		}
		if isConnected {
			continue
		}
		d := &Device{
			ID:       deviceID("mdns:" + e.serial + ":" + e.ip),
			Label:    "待配对设备",
			IP:       e.ip,
			Serial:   addr,
			MDNSName: e.name,
			Status:   "unpaired",
			Paired:   false,
			Volume:   100,
			LastSeen: time.Now(),
		}
		if e.serial != "" {
			d.ID = deviceID("mdns:" + e.serial)
		}
		for _, p := range e.pairing {
			d.PairingEndpoints = append(d.PairingEndpoints, p.Addr)
			d.Status = "pairing_available"
		}
		a.mergeConfig(d)
		next[d.ID] = d
	}

	// Persistent devices not currently visible.
	a.mu.Lock()
	for _, cd := range a.cfg.Devices {
		if _, ok := next[cd.ID]; ok {
			continue
		}
		inNext := false
		for _, d := range next {
			if d.HardwareKey != "" && d.HardwareKey == cd.HardwareKey {
				inNext = true
				break
			}
			if cd.LastSerial != "" && d.Serial == cd.LastSerial {
				inNext = true
				break
			}
		}
		if inNext {
			continue
		}
		next[cd.ID] = &Device{
			ID:          cd.ID,
			HardwareKey: cd.HardwareKey,
			Label:       firstNonEmpty(cd.Label, "离线设备"),
			IP:          cd.LastIP,
			Serial:      cd.LastSerial,
			Status:      "offline",
			Paired:      cd.HardwareKey != "",
			DesiredSync: cd.DesiredSync,
			SyncState:   "offline",
			Volume:      cd.Volume,
			Muted:       cd.Muted,
			LastSeen:    cd.LastSeenAt,
		}
	}
	a.mu.Unlock()

	// Update stream statuses and desired sync.
	for _, d := range next {
		cd := a.cfg.FindDevice(d.ID)
		if cd != nil {
			d.DesiredSync = cd.DesiredSync
			d.Volume = cd.Volume
			d.Muted = cd.Muted
			if cd.Label != "" {
				d.Label = cd.Label
			}
		}
		d.Lanes = a.streams.Status(d.ID)
		d.SyncState = syncState(d)
		if d.Status == "online" && d.Supported && d.DesiredSync {
			if !a.streams.IsDesired(d.ID) {
				a.streams.Start(d.ID, d.Serial, d.SDK)
				go a.applyAudioLater(d.ID, 2*time.Second)
			}
		}
		if d.Status != "online" && a.streams.IsDesired(d.ID) {
			a.streams.Stop(d.ID)
		}
	}

	sortDevices(next)
	a.mu.Lock()
	a.devices = next
	a.order = orderedIDs(next)
	a.pairing = pairingList
	a.lastScan = time.Now()
	a.mu.Unlock()
	return nil
}

func (a *App) mergeConfig(d *Device) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var cd *config.DeviceConfig
	if d.HardwareKey != "" {
		cd = a.cfg.FindDeviceByHardwareKey(d.HardwareKey)
	}
	if cd == nil {
		for i := range a.cfg.Devices {
			c := &a.cfg.Devices[i]
			if d.Serial != "" && c.LastSerial == d.Serial {
				cd = c
				break
			}
			if d.IP != "" && c.LastIP == d.IP {
				cd = c
				break
			}
			if d.MDNSName != "" && c.LastMDNSName == d.MDNSName {
				cd = c
				break
			}
		}
	}
	if cd == nil {
		cd = &config.DeviceConfig{ID: d.ID, Volume: 100, Muted: false}
		a.cfg.Devices = append(a.cfg.Devices, *cd)
		cd = &a.cfg.Devices[len(a.cfg.Devices)-1]
	}
	if cd.ID == "" {
		cd.ID = d.ID
	}
	d.ID = cd.ID
	if lab, ok := a.pendingLabels[d.IP]; ok && lab != "" {
		cd.Label = lab
		delete(a.pendingLabels, d.IP)
	}

	if d.Label == "" {
		d.Label = firstNonEmpty(d.Model, cd.Label, "Android 设备")
	}
	if cd.Label != "" {
		d.Label = cd.Label
	}
	d.Volume = cd.Volume
	d.Muted = cd.Muted
	d.DesiredSync = cd.DesiredSync
	cd.HardwareKey = firstNonEmpty(d.HardwareKey, cd.HardwareKey)
	cd.LastIP = firstNonEmpty(d.IP, cd.LastIP)
	cd.LastSerial = firstNonEmpty(d.Serial, cd.LastSerial)
	cd.LastMDNSName = firstNonEmpty(d.MDNSName, cd.LastMDNSName)
	cd.LastSeenAt = time.Now()
	if d.Status == "online" {
		cd.LastConnectedAt = time.Now()
	}
	if d.SDK > 0 {
		if d.SDK >= 33 {
			cd.SourceStrategy = "playback_output"
		} else {
			cd.SourceStrategy = "voice_output"
		}
	}
}

func (a *App) saveConfigLocked() {
	if err := a.cfg.Save(a.cfgPath); err != nil {
		a.log.Warnf("保存配置失败: %v", err)
	}
}

func (a *App) applyAudioLater(deviceID string, delay time.Duration) {
	time.Sleep(delay)
	a.mu.RLock()
	dev := a.devices[deviceID]
	ok := dev != nil && dev.DesiredSync
	a.mu.RUnlock()
	if !ok {
		return
	}
	if err := a.applyDeviceAudio(deviceID); err != nil {
		a.log.Warnf("应用音频设置失败: %v", err)
	}
}

func (a *App) shouldTryConnect(ip string) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.cfg.Devices == nil {
		return true
	}
	// Rate limit is kept in the device warning-free lastSeen of the mDNS card.
	for _, d := range a.devices {
		if d.IP == ip && time.Since(d.LastSeen) < 10*time.Second && d.Status != "offline" {
			return false
		}
	}
	return true
}

func (a *App) markConnect(ip string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, d := range a.devices {
		if d.IP == ip {
			d.LastSeen = time.Now()
		}
	}
}

func deviceFromProps(serial, ip string, props map[string]string) *Device {
	key := props["ro.serialno"]
	idKey := "hw:" + key
	if key == "" {
		// Do not persist an IP:port as a hardware key; it is unstable.
		idKey = "serial:" + serial
	}
	d := &Device{
		ID:          deviceID(idKey),
		HardwareKey: key,
		Serial:      serial,
		IP:          ip,
		Model:       props["ro.product.model"],
		Brand:       props["ro.product.brand"],
		AndroidVersion: props["ro.build.version.release"],
		SDK:         sdkFromProps(props),
		Volume:      100,
		LastSeen:    time.Now(),
	}
	if d.Model == "" {
		d.Model = "Android 设备"
	}
	if d.Brand == "" {
		d.Brand = props["ro.product.manufacturer"]
	}
	d.Label = d.Model
	return d
}

func sdkFromProps(props map[string]string) int {
	n, _ := strconv.Atoi(props["ro.build.version.sdk"])
	return n
}

func deviceID(key string) string {
	h := sha1.Sum([]byte(key))
	return "dev_" + hex.EncodeToString(h[:4])
}

func serialIP(serial string) string {
	if i := strings.LastIndex(serial, ":"); i > 0 {
		return serial[:i]
	}
	return ""
}

func syncState(d *Device) string {
	if !d.DesiredSync {
		return "stopped"
	}
	if d.Status != "online" {
		return "offline"
	}
	running := 0
	failed := 0
	for _, l := range d.Lanes {
		switch l.State {
		case "running", "starting":
			running++
		case "failed":
			failed++
		}
	}
	if running >= 2 {
		return "running"
	}
	if running == 1 {
		return "degraded"
	}
	if failed > 0 {
		return "error"
	}
	return "starting"
}

func sortDevices(m map[string]*Device) {
	// stable order assigned by orderedIDs
}

func orderedIDs(m map[string]*Device) []string {
	ids := make([]string, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := m[ids[i]], m[ids[j]]
		rank := func(d *Device) int {
			if d.DesiredSync {
				return 0
			}
			if d.Status == "online" {
				return 1
			}
			if d.Status == "unpaired" || d.Status == "pairing_available" {
				return 2
			}
			return 3
		}
		ra, rb := rank(a), rank(b)
		if ra != rb {
			return ra < rb
		}
		return a.Label < b.Label
	})
	return ids
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func (a *App) SyncingCount() int {
	a.mu.RLock()
	defer a.mu.RUnlock()
	n := 0
	for _, d := range a.devices {
		if d.DesiredSync && d.Status == "online" {
			n++
		}
	}
	return n
}

func (a *App) StopAllSync() {
	a.mu.Lock()
	for i := range a.cfg.Devices {
		a.cfg.Devices[i].DesiredSync = false
	}
	for _, d := range a.devices {
		d.DesiredSync = false
		d.SyncState = "stopped"
	}
	a.saveConfigLocked()
	a.mu.Unlock()
	a.streams.StopAll()
	a.log.Infof("已停止全部同步（守护进程继续运行）")
}

func (a *App) memoryBytes() uint64 {
	return winutil.WorkingSetBytes(os.Getpid())
}

func (a *App) childrenMemoryBytes() uint64 {
	var total uint64
	for _, pid := range a.streams.AllPIDs() {
		total += winutil.WorkingSetBytes(pid)
	}
	return total
}

func (a *App) outputSelected() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.cfg.Audio.OutputDeviceID
}

func (a *App) String() string {
	return fmt.Sprintf("AudioLink devices=%d", len(a.devices))
}
