package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

type Config struct {
	Version   int             `json:"version"`
	Server    ServerConfig    `json:"server"`
	Tools     ToolsConfig     `json:"tools"`
	Audio     AudioConfig     `json:"audio"`
	Discovery DiscoveryConfig `json:"discovery"`
	Devices   []DeviceConfig  `json:"devices"`
}

type ServerConfig struct {
	Port                int    `json:"port"`
	OpenBrowserOnLaunch bool   `json:"openBrowserOnLaunch"`
	LogLevel            string `json:"logLevel"`
}

type ToolsConfig struct {
	AdbPath    string `json:"adbPath"`
	ScrcpyPath string `json:"scrcpyPath"`
	PythonPath string `json:"pythonPath"`
	HelperPath string `json:"helperPath"`
}

type AudioConfig struct {
	AudioBufferMs   int    `json:"audioBufferMs"`
	OutputDeviceID  string `json:"outputDeviceId"`
	VolumeReconcileMs int  `json:"volumeReconcileMs"`
}

type DiscoveryConfig struct {
	IntervalMs       int `json:"intervalMs"`
	IdleIntervalMs   int `json:"idleIntervalMs"`
	ConnectTimeoutMs int `json:"connectTimeoutMs"`
}

type DeviceConfig struct {
	ID              string    `json:"id"`
	HardwareKey     string    `json:"hardwareKey"`
	Label           string    `json:"label"`
	LastIP          string    `json:"lastIp"`
	LastSerial      string    `json:"lastSerial"`
	LastMDNSName    string    `json:"lastMdnsName"`
	LastSeenAt      time.Time `json:"lastSeenAt"`
	LastConnectedAt time.Time `json:"lastConnectedAt"`
	DesiredSync     bool      `json:"desiredSync"`
	Volume          int       `json:"volume"`
	Muted           bool      `json:"muted"`
	SourceStrategy  string    `json:"sourceStrategy"`
}

func Default() *Config {
	return &Config{
		Version: 1,
		Server: ServerConfig{
			Port:                51789,
			OpenBrowserOnLaunch: true,
			LogLevel:            "info",
		},
		Audio: AudioConfig{
			AudioBufferMs:     150,
			VolumeReconcileMs: 5000,
		},
		Discovery: DiscoveryConfig{
			IntervalMs:       3000,
			IdleIntervalMs:   10000,
			ConnectTimeoutMs: 6000,
		},
	}
}

func Load(path string) (*Config, error) {
	cfg := Default()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			_ = cfg.Save(path)
			return cfg, nil
		}
		return cfg, err
	}
	if err := json.Unmarshal(data, cfg); err != nil {
		bad := path + ".bad-" + time.Now().Format("20060102-150405")
		_ = os.Rename(path, bad)
		_ = cfg.Save(path)
		return cfg, err
	}
	if cfg.Server.Port == 0 {
		cfg.Server.Port = 51789
	}
	if cfg.Server.LogLevel == "" {
		cfg.Server.LogLevel = "info"
	}
	if cfg.Audio.AudioBufferMs == 0 {
		cfg.Audio.AudioBufferMs = 150
	}
	if cfg.Discovery.IntervalMs == 0 {
		cfg.Discovery.IntervalMs = 3000
	}
	if cfg.Discovery.IdleIntervalMs == 0 {
		cfg.Discovery.IdleIntervalMs = 10000
	}
	if cfg.Discovery.ConnectTimeoutMs == 0 {
		cfg.Discovery.ConnectTimeoutMs = 6000
	}
	for i := range cfg.Devices {
		if cfg.Devices[i].Volume == 0 && !cfg.Devices[i].Muted {
			cfg.Devices[i].Volume = 100
		}
	}
	return cfg, nil
}

func (c *Config) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (c *Config) FindDevice(id string) *DeviceConfig {
	for i := range c.Devices {
		if c.Devices[i].ID == id {
			return &c.Devices[i]
		}
	}
	return nil
}

func (c *Config) FindDeviceByHardwareKey(key string) *DeviceConfig {
	if key == "" {
		return nil
	}
	for i := range c.Devices {
		if c.Devices[i].HardwareKey == key {
			return &c.Devices[i]
		}
	}
	return nil
}

func (c *Config) UpsertDevice(d DeviceConfig) *DeviceConfig {
	for i := range c.Devices {
		if c.Devices[i].ID == d.ID || (d.HardwareKey != "" && c.Devices[i].HardwareKey == d.HardwareKey) {
			c.Devices[i] = d
			return &c.Devices[i]
		}
	}
	c.Devices = append(c.Devices, d)
	return &c.Devices[len(c.Devices)-1]
}
