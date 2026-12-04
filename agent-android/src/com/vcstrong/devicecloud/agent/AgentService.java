package com.vcstrong.devicecloud.agent;

import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.os.IBinder;
import android.util.Log;

import org.json.JSONObject;

import java.util.concurrent.Executors;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.TimeUnit;

/** 常驻心跳：每 30 秒把在线状态与电量/网络报给平台。必须是 public，否则系统实例化 Service 时会抛 IllegalAccessException。 */
public class AgentService extends Service {
    private ScheduledExecutorService pool;

    @Override
    public void onCreate() {
        super.onCreate();
        final SharedPreferences sp = getSharedPreferences("dc", Context.MODE_PRIVATE);
        final String base = MainActivity.trimSlash(sp.getString("base", ""));
        final String token = sp.getString("agentToken", "");
        pool = Executors.newSingleThreadScheduledExecutor();
        pool.scheduleWithFixedDelay(new Runnable() {
            @Override
            public void run() {
                if (base.length() == 0) return;
                JSONObject body = new JSONObject();
                try {
                    body.put("agentToken", token);
                    body.put("ip", MainActivity.localIP());
                    body.put("network", "Wi-Fi");
                    MainActivity.post(base + "/api/v1/wireless/heartbeat", body.toString());
                } catch (Exception e) {
                    Log.w("DCAgent", "heartbeat failed: " + e.getMessage());
                }
            }
        }, 10, 30, TimeUnit.SECONDS);
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        return START_STICKY;
    }

    @Override
    public void onDestroy() {
        if (pool != null) pool.shutdownNow();
        super.onDestroy();
    }

    @Override
    public IBinder onBind(Intent intent) {
        return null;
    }
}
