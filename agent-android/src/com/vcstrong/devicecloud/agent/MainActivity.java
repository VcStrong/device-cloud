package com.vcstrong.devicecloud.agent;

import android.app.Activity;
import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.os.Build;
import android.os.IBinder;
import android.provider.Settings;
import android.util.Log;
import android.widget.TextView;

import org.json.JSONObject;

import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.InetAddress;
import java.net.URL;
import java.nio.charset.StandardCharsets;
import java.util.concurrent.Executors;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.TimeUnit;

/** 平台随包安装的最小控制程序：扫码/一键接入后上报设备信息，并常驻心跳。 */
public class MainActivity extends Activity {
    private static final String TAG = "DCAgent";
    private TextView status;

    @Override
    protected void onCreate(android.os.Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        status = new TextView(this);
        status.setTextSize(16);
        status.setPadding(32, 48, 32, 32);
        setContentView(status);

        Intent in = getIntent();
        final String base = trimSlash(in.getStringExtra("url"));
        final String token = in.getStringExtra("token");
        final String serial = in.getStringExtra("serial");
        if (base == null || base.length() == 0) {
            status.setText("请从群测平台扫码或点「一键转无线」接入，勿直接打开本程序。");
            return;
        }
        status.setText("正在注册到 " + base + " …");
        Executors.newSingleThreadExecutor().execute(new Runnable() {
            @Override
            public void run() {
                doRegister(base, token, serial);
            }
        });
    }

    private void doRegister(String base, String token, String serial) {
        String id = serial == null || serial.length() == 0
                ? Settings.Secure.getString(getContentResolver(), Settings.Secure.ANDROID_ID)
                : serial;
        JSONObject body = new JSONObject();
        try {
            if (token != null && token.length() > 0) body.put("token", token);
            body.put("serial", id);
            body.put("model", Build.MODEL);
            body.put("brand", Build.BRAND);
            body.put("androidVersion", Build.VERSION.RELEASE);
            body.put("ip", localIP());
            body.put("port", 5555);
            String resp = post(base + "/api/v1/wireless/register", body.toString());
            JSONObject data = new JSONObject(resp).optJSONObject("data");
            final String agentToken = data == null ? "" : data.optString("agentToken", "");
            SharedPreferences sp = getSharedPreferences("dc", Context.MODE_PRIVATE);
            sp.edit().putString("base", base).putString("agentToken", agentToken).apply();
            Intent svc = new Intent(this, AgentService.class);
            startService(svc);
            runOnUiThread(new Runnable() {
                @Override
                public void run() {
                    status.setText("已接入群测平台：" + id + "\n控制程序保持运行即可维持在线状态。");
                }
            });
        } catch (final Exception e) {
            Log.e(TAG, "register failed", e);
            runOnUiThread(new Runnable() {
                @Override
                public void run() {
                    status.setText("注册失败：" + e.getMessage());
                }
            });
        }
    }

    static String trimSlash(String s) {
        return s == null ? "" : s.replaceAll("/+$", "");
    }

    /** 手机的局域网 IPv4：优先 Wi-Fi 网卡（wlan*），其次有线 / 其他；跳过蜂窝和虚拟网卡，避免把流量地址报给平台。 */
    static String localIP() {
        String fallback = "";
        try {
            java.util.Enumeration<java.net.NetworkInterface> nis = java.net.NetworkInterface.getNetworkInterfaces();
            while (nis != null && nis.hasMoreElements()) {
                java.net.NetworkInterface ni = nis.nextElement();
                if (ni.isLoopback() || !ni.isUp()) continue;
                String name = ni.getName() == null ? "" : ni.getName().toLowerCase();
                if (name.startsWith("rmnet") || name.startsWith("ccmni") || name.startsWith("dummy")
                        || name.startsWith("tun") || name.startsWith("p2p") || name.startsWith("pdp")) continue;
                java.util.Enumeration<InetAddress> addrs = ni.getInetAddresses();
                while (addrs.hasMoreElements()) {
                    InetAddress a = addrs.nextElement();
                    if (!(a instanceof java.net.Inet4Address) || a.isLoopbackAddress() || a.isLinkLocalAddress()) continue;
                    if (name.startsWith("wlan")) return a.getHostAddress();
                    if (fallback.length() == 0) fallback = a.getHostAddress();
                }
            }
        } catch (Exception ignored) { /* 取不到就返回空，由平台提示连 Wi-Fi */ }
        return fallback;
    }

    static String post(String url, String json) throws Exception {
        HttpURLConnection c = (HttpURLConnection) new URL(url).openConnection();
        c.setRequestMethod("POST");
        c.setRequestProperty("Content-Type", "application/json; charset=utf-8");
        c.setConnectTimeout(8000);
        c.setReadTimeout(8000);
        c.setDoOutput(true);
        OutputStream os = c.getOutputStream();
        os.write(json.getBytes(StandardCharsets.UTF_8));
        os.close();
        int code = c.getResponseCode();
        byte[] buf = new byte[8192];
        java.io.ByteArrayOutputStream bos = new java.io.ByteArrayOutputStream();
        java.io.InputStream is = code < 400 ? c.getInputStream() : c.getErrorStream();
        if (is != null) {
            int n;
            while ((n = is.read(buf)) > 0) bos.write(buf, 0, n);
            is.close();
        }
        String out = new String(bos.toByteArray(), StandardCharsets.UTF_8);
        if (code >= 400) throw new IllegalStateException("HTTP " + code + " " + out);
        return out;
    }
}
