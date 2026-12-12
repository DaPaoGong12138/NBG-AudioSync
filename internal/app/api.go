package app

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"time"

	"audiolink/internal/discovery"
	"audiolink/internal/webui"
)

const Version = "0.2.4"

func (a *App) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/ping", a.handlePing)
	mux.HandleFunc("GET /api/state", a.handleState)
	mux.HandleFunc("GET /api/logs", a.handleLogs)
	mux.HandleFunc("POST /api/discovery/refresh", a.handleRefresh)
	mux.HandleFunc("POST /api/pair", a.handlePair)
	mux.HandleFunc("POST /api/devices/{id}/connect", a.handleConnect)
	mux.HandleFunc("POST /api/devices/{id}/sync", a.handleSync)
	mux.HandleFunc("PATCH /api/devices/{id}", a.handlePatchDevice)
	mux.HandleFunc("PATCH /api/audio", a.handlePatchAudio)
	mux.HandleFunc("POST /api/quit", a.handleQuit)

	sub, err := fs.Sub(webui.FS, "static")
	if err == nil {
		mux.Handle("GET /", http.FileServer(http.FS(sub)))
	}
	return a.security(mux)
}

func (a *App) security(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if host != "" &&
			!strings.HasPrefix(host, "127.0.0.1:") &&
			!strings.HasPrefix(host, "localhost:") {
			writeErr(w, http.StatusForbidden, "FORBIDDEN", "只允许本机访问")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			ct := strings.ToLower(r.Header.Get("Content-Type"))
			if !strings.Contains(ct, "application/json") {
				writeErr(w, http.StatusUnsupportedMediaType, "BAD_REQUEST", "需要 application/json")
				return
			}
			if o := r.Header.Get("Origin"); o != "" {
				if o != "http://"+host && o != "https://"+host {
					writeErr(w, http.StatusForbidden, "FORBIDDEN", "跨站请求被拒绝")
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (a *App) handlePing(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"app":       "AudioLink",
		"version":   Version,
		"pid":       os.Getpid(),
		"startedAt": a.startedAt.Format(time.RFC3339),
	})
}

func (a *App) handleState(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.lastStateAt = time.Now()
	ids := append([]string(nil), a.order...)
	devs := make([]*Device, 0, len(ids))
	for _, id := range ids {
		if d := a.devices[id]; d != nil {
			devs = append(devs, d)
		}
	}
	pairing := append([]PairingEndpoint(nil), a.pairing...)
	lastScan := a.lastScan
	outID := a.cfg.Audio.OutputDeviceID
	syncing := 0
	for _, d := range a.devices {
		if d.DesiredSync && d.Status == "online" {
			syncing++
		}
	}
	a.mu.Unlock()

	audioDevs := a.audio.Devices()
	audioState := map[string]any{
		"available":  a.audio.Available(),
		"error":      a.audio.LastError(),
		"devices":    audioDevs,
		"defaultId":  a.audio.DefaultID(),
		"selectedId": outID,
	}

	daemonMem := a.memoryBytes()
	childrenMem := a.childrenMemoryBytes()
	state := map[string]any{
		"server": map[string]any{
			"pid":                 os.Getpid(),
			"version":             Version,
			"uptimeSec":           int64(time.Since(a.startedAt).Seconds()),
			"memoryBytes":         daemonMem,
			"childrenMemoryBytes": childrenMem,
			"totalMemoryBytes":    daemonMem + childrenMem,
		},
		"tools": map[string]any{
			"adb":    map[string]any{"ok": a.paths.AdbVersion != "", "version": a.paths.AdbVersion},
			"scrcpy": map[string]any{"ok": a.paths.ScrcpyVersion != "", "version": a.paths.ScrcpyVersion},
			"audio":  map[string]any{"ok": a.audio.Available(), "error": a.audio.LastError()},
		},
		"audio":     audioState,
		"devices":   devs,
		"pairing":   pairing,
		"syncing":   syncing,
		"discovery": map[string]any{"lastScan": lastScan.Format(time.RFC3339), "pairingCount": len(pairing)},
	}
	writeJSON(w, http.StatusOK, state)
}

func (a *App) handleLogs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"logs": a.log.Entries()})
}

func (a *App) handleRefresh(w http.ResponseWriter, r *http.Request) {
	select {
	case a.scanTrigger <- struct{}{}:
	default:
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handlePair(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Endpoint string `json:"endpoint"`
		Code     string `json:"code"`
		Label    string `json:"label"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	req.Code = strings.TrimSpace(req.Code)
	if len(req.Code) != 6 || strings.Trim(req.Code, "0123456789") != "" {
		writeErr(w, http.StatusBadRequest, "PAIRING_CODE_INVALID", "配对码必须是 6 位数字")
		return
	}
	if req.Endpoint == "" {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "缺少配对地址")
		return
	}

	// Re-scan and verify the pairing endpoint is still advertised.
	services, _ := discovery.MDNS(a.paths.Adb, 4*time.Second)
	found := false
	ip := ""
	for _, s := range services {
		if s.Kind == "pairing" && s.Addr == req.Endpoint {
			found = true
			ip = s.IP
			break
		}
	}
	if !found {
		writeErr(w, http.StatusConflict, "PAIRING_SERVICE_GONE", "配对服务已消失，请在设备上重新打开「使用配对码配对设备」")
		return
	}

	out, err := discovery.Pair(a.paths.Adb, req.Endpoint, req.Code, 25*time.Second)
	low := strings.ToLower(out)
	if err != nil || !strings.Contains(low, "successfully paired") {
		switch {
		case strings.Contains(low, "wrong") || strings.Contains(low, "invalid") || strings.Contains(low, "failed to authenticate"):
			writeErr(w, http.StatusBadRequest, "PAIRING_CODE_INVALID", "配对码错误或已过期，请查看设备上的 6 位数字")
		case strings.Contains(low, "refused") || strings.Contains(low, "cannot connect") || strings.Contains(low, "failed to connect"):
			writeErr(w, http.StatusConflict, "PAIRING_SERVICE_GONE", "配对服务已消失，请重新打开配对弹窗")
		case strings.Contains(low, "timed out") || strings.Contains(strings.ToLower(errString(err)), "timeout"):
			writeErr(w, http.StatusGatewayTimeout, "PAIRING_TIMEOUT", "配对超时，请重试")
		default:
			writeErr(w, http.StatusBadRequest, "PAIRING_FAILED", "配对失败："+strings.TrimSpace(out))
		}
		a.log.Warnf("配对 %s 失败: %v %s", req.Endpoint, err, strings.TrimSpace(out))
		return
	}
	a.log.Infof("配对成功: %s", req.Endpoint)

	// Find the connect endpoint for the same IP and connect.
	connectAddr := ""
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		svcs, _ := discovery.MDNS(a.paths.Adb, 4*time.Second)
		for _, s := range svcs {
			if s.Kind == "connect" && s.IP == ip {
				connectAddr = s.Addr
				break
			}
		}
		if connectAddr != "" {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if connectAddr != "" {
		_, _ = discovery.Connect(a.paths.Adb, connectAddr, 6*time.Second)
	}
	if req.Label != "" && ip != "" {
		a.mu.Lock()
		a.pendingLabels[ip] = strings.TrimSpace(req.Label)
		a.mu.Unlock()
	}
	select {
	case a.scanTrigger <- struct{}{}:
	default:
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "connectEndpoint": connectAddr})
}

func (a *App) handleConnect(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	a.mu.RLock()
	d := a.devices[id]
	a.mu.RUnlock()
	if d == nil || d.Serial == "" {
		writeErr(w, http.StatusNotFound, "DEVICE_NOT_FOUND", "设备不存在")
		return
	}
	out, err := discovery.Connect(a.paths.Adb, d.Serial, 8*time.Second)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "CONNECT_FAILED", "连接失败："+strings.TrimSpace(out))
		return
	}
	select {
	case a.scanTrigger <- struct{}{}:
	default:
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": strings.TrimSpace(out)})
}

func (a *App) handleSync(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	a.mu.Lock()
	d := a.devices[id]
	if d == nil {
		a.mu.Unlock()
		writeErr(w, http.StatusNotFound, "DEVICE_NOT_FOUND", "设备不存在")
		return
	}
	if req.Enabled && d.Status != "online" {
		a.mu.Unlock()
		writeErr(w, http.StatusConflict, "DEVICE_OFFLINE", "设备当前离线，无法开始同步")
		return
	}
	if req.Enabled && !d.Supported {
		a.mu.Unlock()
		writeErr(w, http.StatusConflict, "SDK_UNSUPPORTED", "设备系统版本不支持（需要 Android 11+）")
		return
	}
	cd := a.cfg.FindDevice(id)
	if cd != nil {
		cd.DesiredSync = req.Enabled
	}
	d.DesiredSync = req.Enabled
	serial, sdk := d.Serial, d.SDK
	a.saveConfigLocked()
	a.mu.Unlock()

	if req.Enabled {
		a.streams.Start(id, serial, sdk)
		go a.applyAudioLater(id, 2*time.Second)
	} else {
		a.streams.Stop(id)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handlePatchDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Label  *string `json:"label"`
		Volume *int    `json:"volume"`
		Muted  *bool   `json:"muted"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	a.mu.Lock()
	d := a.devices[id]
	if d == nil {
		a.mu.Unlock()
		writeErr(w, http.StatusNotFound, "DEVICE_NOT_FOUND", "设备不存在")
		return
	}
	cd := a.cfg.FindDevice(id)
	if cd != nil {
		if req.Label != nil {
			cd.Label = strings.TrimSpace(*req.Label)
			d.Label = cd.Label
		}
		if req.Volume != nil {
			v := *req.Volume
			if v < 0 {
				v = 0
			}
			if v > 100 {
				v = 100
			}
			cd.Volume = v
			d.Volume = v
		}
		if req.Muted != nil {
			cd.Muted = *req.Muted
			d.Muted = *req.Muted
		}
		a.saveConfigLocked()
	}
	a.mu.Unlock()
	var warn string
	if err := a.applyDeviceAudio(id); err != nil {
		warn = err.Error()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "warning": warn})
}

func (a *App) handlePatchAudio(w http.ResponseWriter, r *http.Request) {
	var req struct {
		OutputDeviceID string `json:"outputDeviceId"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	a.mu.Lock()
	a.cfg.Audio.OutputDeviceID = req.OutputDeviceID
	a.saveConfigLocked()
	a.mu.Unlock()

	pids := a.streams.AllPIDs()
	var warn string
	if len(pids) > 0 {
		if req.OutputDeviceID != "" {
			if err := a.audio.Route(pids, req.OutputDeviceID); err != nil {
				warn = err.Error()
			}
		} else if err := a.audio.Clear(pids); err != nil {
			warn = err.Error()
		}
		a.applyAllVolumes(pids)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "warning": warn})
}

func (a *App) handleQuit(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	go func() {
		time.Sleep(250 * time.Millisecond)
		a.Quit()
	}()
}

func (a *App) applyDeviceAudio(deviceID string) error {
	a.mu.RLock()
	d := a.devices[deviceID]
	outID := a.cfg.Audio.OutputDeviceID
	a.mu.RUnlock()
	if d == nil {
		return nil
	}
	pids := a.streams.PIDs(deviceID)
	if len(pids) == 0 {
		return nil
	}
	var errs []string
	if outID != "" {
		if err := a.audio.Route(pids, outID); err != nil {
			errs = append(errs, "输出路由: "+err.Error())
		}
	} else if err := a.audio.Clear(pids); err != nil {
		errs = append(errs, "清除路由: "+err.Error())
	}
	if err := a.audio.SetVolume(pids, d.Volume, d.Muted); err != nil {
		errs = append(errs, "音量: "+err.Error())
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

func (a *App) applyAllVolumes(pids []int) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, d := range a.devices {
		if !d.DesiredSync {
			continue
		}
		own := a.streams.PIDs(d.ID)
		if len(own) == 0 {
			continue
		}
		_ = a.audio.SetVolume(own, d.Volume, d.Muted)
	}
}

func (a *App) Quit() {
	a.quitOnce.Do(func() {
		a.log.Infof("退出中…")
		a.mu.Lock()
		for i := range a.cfg.Devices {
			a.cfg.Devices[i].DesiredSync = false
		}
		a.saveConfigLocked()
		a.mu.Unlock()
		pids := a.streams.AllPIDs()
		a.streams.StopAll()
		if len(pids) > 0 {
			_ = a.audio.Clear(pids)
		}
		close(a.quit)
	})
}

func decodeJSON(r *http.Request, v any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	return dec.Decode(v)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{
		"error": map[string]any{"code": errCode, "message": msg, "retryable": true},
	})
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
