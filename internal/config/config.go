// Package config 读取 config.yaml 与环境变量。所有数字类默认值都可在配置中修改。
package config

import (
	"os"
	"path/filepath"
	"strconv"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Listen    string `yaml:"listen"`
	PublicURL string `yaml:"public_url"`
	DataDir   string `yaml:"data_dir"`
	WebDist   string `yaml:"web_dist"`
	Timezone  string `yaml:"timezone"`
	TLSCert   string `yaml:"tls_cert"`
	TLSKey    string `yaml:"tls_key"`

	AdminUser     string `yaml:"admin_user"`     // 环境变量 DC_ADMIN_USER
	AdminPassword string `yaml:"admin_password"` // 环境变量 DC_ADMIN_PASSWORD
	JWTSecret     string `yaml:"jwt_secret"`     // 环境变量 DC_JWT_SECRET；为空时自动生成并保存在库里
	ProviderToken string `yaml:"provider_token"` // 环境变量 DC_PROVIDER_TOKEN；为空时自动生成
	TokenTTL      Dur    `yaml:"token_ttl"`

	ADBPath     string `yaml:"adb_path"`
	AppiumPath  string `yaml:"appium_path"`
	AppiumPorts [2]int `yaml:"appium_ports"`
	ScrcpyPath  string `yaml:"scrcpy_server"`
	ForwardBase int    `yaml:"forward_port_base"`

	EmbeddedProvider bool   `yaml:"embedded_provider"`
	ProviderName     string `yaml:"provider_name"`

	LeaseTTL          Dur   `yaml:"lease_ttl"`
	LeaseMaxTTL       Dur   `yaml:"lease_max_ttl"`
	LeaseGrace        Dur   `yaml:"lease_grace"`
	RecordMax         Dur   `yaml:"record_max"`
	APKMaxBytes       int64 `yaml:"apk_max_bytes"`
	APKKeep           int   `yaml:"apk_keep"`
	ArtifactRetention Dur   `yaml:"artifact_retention"`
	AuditRetention    Dur   `yaml:"audit_retention"`
	MaxLiveStreams    int   `yaml:"max_live_streams"`
	MaxDevices        int   `yaml:"max_devices_per_provider"`
	ShellTimeout      Dur   `yaml:"shell_timeout"`
}

// Dur 支持 "30m" 这类写法。
type Dur struct{ time.Duration }

func (d *Dur) UnmarshalYAML(v *yaml.Node) error {
	p, err := time.ParseDuration(v.Value)
	if err != nil {
		return err
	}
	d.Duration = p
	return nil
}

func Default() *Config {
	return &Config{
		Listen:            ":8080",
		DataDir:           "data",
		Timezone:          "Asia/Shanghai",
		TokenTTL:          Dur{12 * time.Hour},
		ADBPath:           "adb",
		AppiumPath:        "appium",
		AppiumPorts:       [2]int{4723, 4823},
		ScrcpyPath:        "assets/scrcpy/scrcpy-server-v3.3.3",
		ForwardBase:       27200,
		EmbeddedProvider:  true,
		LeaseTTL:          Dur{30 * time.Minute},
		LeaseMaxTTL:       Dur{8 * time.Hour},
		LeaseGrace:        Dur{60 * time.Second},
		RecordMax:         Dur{10 * time.Minute},
		APKMaxBytes:       1 << 30,
		APKKeep:           50,
		ArtifactRetention: Dur{30 * 24 * time.Hour},
		AuditRetention:    Dur{180 * 24 * time.Hour},
		MaxLiveStreams:    6,
		MaxDevices:        30,
		ShellTimeout:      Dur{30 * time.Second},
	}
}

// Load 读取配置文件（可不存在），再用环境变量覆盖。
func Load(path string) (*Config, error) {
	c := Default()
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		if err == nil {
			if err := yaml.Unmarshal(b, c); err != nil {
				return nil, err
			}
		}
	}
	env := func(k string, dst *string) {
		if v := os.Getenv(k); v != "" {
			*dst = v
		}
	}
	env("DC_LISTEN", &c.Listen)
	env("DC_PUBLIC_URL", &c.PublicURL)
	env("DC_DATA_DIR", &c.DataDir)
	env("DC_WEB_DIST", &c.WebDist)
	env("DC_ADMIN_USER", &c.AdminUser)
	env("DC_ADMIN_PASSWORD", &c.AdminPassword)
	env("DC_JWT_SECRET", &c.JWTSecret)
	env("DC_PROVIDER_TOKEN", &c.ProviderToken)
	env("DC_ADB", &c.ADBPath)
	env("DC_APPIUM", &c.AppiumPath)
	env("DC_SCRCPY_SERVER", &c.ScrcpyPath)
	env("DC_TIMEZONE", &c.Timezone)
	if v := os.Getenv("DC_EMBEDDED_PROVIDER"); v != "" {
		c.EmbeddedProvider, _ = strconv.ParseBool(v)
	}
	if c.ProviderName == "" {
		h, _ := os.Hostname()
		c.ProviderName = h
		if c.ProviderName == "" {
			c.ProviderName = "local"
		}
	}
	return c, nil
}

func (c *Config) Path(parts ...string) string {
	return filepath.Join(append([]string{c.DataDir}, parts...)...)
}

// Location 服务器时区（cron 用），默认 Asia/Shanghai。
func (c *Config) Location() *time.Location {
	loc, err := time.LoadLocation(c.Timezone)
	if err != nil {
		return time.FixedZone("CST", 8*3600)
	}
	return loc
}
