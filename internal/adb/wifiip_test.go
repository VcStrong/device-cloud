package adb

import "testing"

func TestParseWifiIP(t *testing.T) {
	cases := []struct{ name, out, want string }{
		{"ip addr wlan0", "24: wlan0: <BROADCAST,MULTICAST,UP,LOWER_UP> mtu 1500\n    inet 192.168.1.42/24 brd 192.168.1.255 scope global wlan0\n", "192.168.1.42"},
		{"ip route 跳过蜂窝", "10.20.30.0/24 dev rmnet_data0 proto kernel scope link src 10.20.30.5\n192.168.31.0/24 dev wlan0 proto kernel scope link src 192.168.31.88\n", "192.168.31.88"},
		{"老 ifconfig", "wlan0     Link encap:Ethernet  HWaddr 00:11:22:33:44:55\n          inet addr:172.16.5.9  Bcast:172.16.5.255  Mask:255.255.255.0\n", "172.16.5.9"},
		{"getprop", "192.168.0.7\n", "192.168.0.7"},
		{"ip -o 非 wlan0 网卡", "3: lo    inet 127.0.0.1/8 scope host lo\n31: wlan1    inet 10.0.0.23/24 brd 10.0.0.255 scope global wlan1\n", "10.0.0.23"},
		{"设备不存在", "Device \"wlan0\" does not exist.\n", ""},
		{"adbd 重启中", "error: device 'ADF4C20117005344' not found\n", ""},
		{"只有蜂窝", "10.20.30.0/24 dev rmnet_data0 proto kernel scope link src 10.20.30.5\n", ""},
		{"空", "", ""},
	}
	for _, c := range cases {
		if got := ParseWifiIP(c.out); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}
