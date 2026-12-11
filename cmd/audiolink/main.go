package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"audiolink/internal/app"
	"audiolink/internal/config"
	"audiolink/internal/logging"
	"audiolink/internal/tools"
	"audiolink/internal/tray"
	"audiolink/internal/winutil"
)

func main() {
	debug := flag.Bool("debug", false, "debug logging")
	quitNow := flag.Bool("quit", false, "quit the running AudioLink instance")
	dataFlag := flag.String("data", "", "data directory (default: directory of the exe)")
	flag.Parse()

	exe, err := os.Executable()
	if err != nil {
		return
	}
	dataDir := *dataFlag
	if dataDir == "" {
		dataDir = filepath.Dir(exe)
	}
	_ = os.MkdirAll(dataDir, 0o755)
	cfgPath := filepath.Join(dataDir, "config.json")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		// Load returns defaults even when it backs up a bad file.
	}
	if *debug {
		cfg.Server.LogLevel = "debug"
	}
	log := logging.New(filepath.Join(dataDir, "logs"), cfg.Server.LogLevel)
	defer log.Close()

	addr := fmt.Sprintf("127.0.0.1:%d", cfg.Server.Port)
	url := "http://" + addr + "/"

	if *quitNow || isQuitArg() {
		quitInstance(addr)
		return
	}

	if !isAudioLinkRunning(addr) {
		// Continue below and become the daemon.
	} else {
		winutil.OpenBrowser(url)
		return
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		if isAudioLinkRunning(addr) {
			winutil.OpenBrowser(url)
			return
		}
		log.Errorf("端口 %d 被占用: %v", cfg.Server.Port, err)
		winutil.MessageBox("AudioLink 音频同步", fmt.Sprintf("端口 %d 被其他程序占用，无法启动。", cfg.Server.Port))
		return
	}

	paths, err := tools.Resolve(cfg.Tools)
	if err != nil {
		log.Errorf("工具检查失败: %v", err)
		winutil.MessageBox("AudioLink 音频同步", err.Error())
		return
	}
	if err := tools.EnsurePrivateScrcpy(dataDir, paths); err != nil {
		log.Warnf("私有 scrcpy 副本准备失败，使用原安装: %v", err)
	}

	a := app.New(cfgPath, dataDir, cfg, log, paths)
	srv := &http.Server{Handler: a.Handler()}

	go a.Run()

	iconPath := filepath.Join(dataDir, "nbg-audio.ico")
	tr, trayErr := tray.New(tray.Options{
		Tooltip:  "倪爆根音频同步 · 运行中",
		IconPath: iconPath,
		Open:     func() { winutil.OpenBrowser(url) },
		StopAll:  func() { a.StopAllSync() },
		Quit:     func() { a.Quit() },
	})
	if trayErr != nil {
		log.Warnf("系统托盘创建失败: %v", trayErr)
	} else if _, err := os.Stat(iconPath); err == nil {
		log.Infof("系统托盘已创建（自定义图标）")
	} else {
		log.Warnf("系统托盘已创建，但自定义图标不存在: %s", iconPath)
	}
	if tr != nil {
		go func() {
			t := time.NewTicker(5 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-a.Done():
					return
				case <-t.C:
					if n := a.SyncingCount(); n > 0 {
						tr.SetTooltip(fmt.Sprintf("倪爆根音频同步 · 同步中 %d 台", n))
					} else {
						tr.SetTooltip("倪爆根音频同步 · 运行中")
					}
				}
			}
		}()
	}

	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Errorf("HTTP 服务退出: %v", err)
		}
	}()

	if cfg.Server.OpenBrowserOnLaunch {
		winutil.OpenBrowser(url)
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case <-sig:
			a.Quit()
		case <-a.Done():
		}
	}()

	<-a.Done()
	if tr != nil {
		tr.Stop()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

func isAudioLinkRunning(addr string) bool {
	client := &http.Client{Timeout: 800 * time.Millisecond}
	resp, err := client.Get("http://" + addr + "/api/ping")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return resp.StatusCode == 200 && strings.Contains(string(b), `"app":"AudioLink"`)
}

func quitInstance(addr string) {
	body := strings.NewReader("{}")
	req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/api/quit", body)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 2 * time.Second}
	_, _ = client.Do(req)
}

func isQuitArg() bool {
	for _, a := range os.Args[1:] {
		if a == "--quit" || a == "-quit" {
			return true
		}
	}
	return false
}
