// Package config 读取 config.yaml 与环境变量。所有数字类默认值都可在配置中修改。
package config

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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

	// TrustedProxies 只有来自这些地址（CIDR / IP）的请求才信任 X-Forwarded-For / X-Real-IP
	TrustedProxies []string `yaml:"trusted_proxies"`
	// OutboundAllowPrivate CI 下载 APK / 回调能否访问内网地址（10/8、172.16/12、192.168/16 等）。
	// 回环、链路本地（含云元数据 169.254.169.254）、组播、未指定地址始终禁止。
	OutboundAllowPrivate bool `yaml:"outbound_allow_private"`
	// JobEnvPassthrough 自动化脚本额外继承的 Hub 环境变量（默认只给 PATH / HOME / ANDROID_HOME 等白名单）
	JobEnvPassthrough []string `yaml:"job_env_passthrough"`
	// RunQueueTimeout 任务项排队超过这个时间还拿不到设备就标成 blocked
	RunQueueTimeout Dur `yaml:"run_queue_timeout"`

	// M4 知识库适配层 / 报告回写（REQ-026、027）
	KBMCPURL     string `yaml:"kb_mcp_url"`      // KB MCP 网关地址；空 = 未配置，走本地缓存降级
	KBMCPToken   string `yaml:"kb_mcp_token"`    // 环境变量 DC_KB_MCP_TOKEN，机密不落库
	ZentaoURL    string `yaml:"zentao_url"`      // 禅道地址（报告回写）
	JenkinsURL   string `yaml:"jenkins_url"`     // Jenkins 地址

	// 无线连接 / 扫码注册（REQ-028）
	WirelessReconnect Dur    `yaml:"wireless_reconnect"`  // 记忆设备掉线自动重连间隔（默认 30s）
	WirelessAgentURL  string `yaml:"wireless_agent_url"`  // 手机端控制程序安装包地址；空 = 用平台内置 APK
	WirelessAgentAPK  string `yaml:"wireless_agent_apk"`  // 内置控制程序 APK 路径（一键接入时 adb 安装）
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
		Listen:            ":22555",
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

		OutboundAllowPrivate: true,
		RunQueueTimeout:      Dur{2 * time.Hour},
		WirelessReconnect:    Dur{30 * time.Second},
		WirelessAgentAPK:     "assets/agent/device-cloud-agent.apk",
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
	env("DC_KB_MCP_URL", &c.KBMCPURL)
	env("DC_KB_MCP_TOKEN", &c.KBMCPToken)
	env("DC_ZENTAO_URL", &c.ZentaoURL)
	env("DC_JENKINS_URL", &c.JenkinsURL)
	env("DC_WIRELESS_AGENT_URL", &c.WirelessAgentURL)
	env("DC_WIRELESS_AGENT_APK", &c.WirelessAgentAPK)
	if v := os.Getenv("DC_WIRELESS_RECONNECT"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			c.WirelessReconnect = Dur{d}
		}
	}
	if v := os.Getenv("DC_TRUSTED_PROXIES"); v != "" {
		c.TrustedProxies = strings.Split(v, ",")
	}
	if v := os.Getenv("DC_OUTBOUND_ALLOW_PRIVATE"); v != "" {
		c.OutboundAllowPrivate, _ = strconv.ParseBool(v)
	}
	if v := os.Getenv("DC_EMBEDDED_PROVIDER"); v != "" {
		c.EmbeddedProvider, _ = strconv.ParseBool(v)
	}
	c.ScrcpyPath = resolveAsset(c.ScrcpyPath)
	c.WirelessAgentAPK = resolveAsset(c.WirelessAgentAPK)
	if c.ProviderName == "" {
		h, _ := os.Hostname()
		c.ProviderName = h
		c.ScrcpyPath = resolveAsset(c.ScrcpyPath)
		if c.ProviderName == "" {
			c.ProviderName = "local"
		}
	}
	return c, nil
}

func (c *Config) Path(parts ...string) string {
	return filepath.Join(append([]string{c.DataDir}, parts...)...)
}

// PublicBaseURL 对外可访问地址：未配置 public_url 时按「本机第一个内网 IPv4 + 监听端口」推导，
// 让扫码的手机能直接访问平台（REQ-028）。
func (c *Config) PublicBaseURL() string {
	if strings.TrimSpace(c.PublicURL) != "" {
		return strings.TrimRight(c.PublicURL, "/")
	}
	_, port, err := net.SplitHostPort(c.Listen)
	if err != nil || port == "" {
		_, port, _ = net.SplitHostPort(Default().Listen)
	}
	if port == "" {
		port = "22555"
	}
	ifaces, _ := net.Interfaces()
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipnet.IP.To4()
			if ip == nil || ip.IsLoopback() {
				continue
			}
			return "http://" + net.JoinHostPort(ip.String(), port)
		}
	}
	return "http://127.0.0.1:" + port
}

// Location 服务器时区（cron 用），默认 Asia/Shanghai。
func (c *Config) Location() *time.Location {
	loc, err := time.LoadLocation(c.Timezone)
	if err != nil {
		return time.FixedZone("CST", 8*3600)
	}
	return loc
}

// resolveAsset 相对路径的资源（scrcpy-server）：先按当前目录找，找不到再按可执行文件所在目录及其上一级找，
// 这样从任意目录、或 launchd 启动 bin/hub 都能找到 assets/。
func resolveAsset(p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	if _, err := os.Stat(p); err == nil {
		abs, _ := filepath.Abs(p)
		return abs
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		for _, base := range []string{dir, filepath.Dir(dir)} {
			if cand := filepath.Join(base, p); fileExists(cand) {
				return cand
			}
		}
	}
	return p
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
