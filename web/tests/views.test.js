import { describe, it, expect } from 'vitest';
import { stepSummary } from '../src/views/groupctl/GroupControl.js';
import { matchSummary } from '../src/views/jobs/JobList.js';
import { isUsbDevice, usbConvertible } from '../src/lib/devices.js';

describe('view helpers', () => {
  it('step summary', () => {
    expect(stepSummary({ type: 'tap', x: 0.52, y: 0.31 })).toBe('点击 (0.52, 0.31)');
    expect(stepSummary({ type: 'wait', durationMs: 2000 })).toBe('等待 2.0s');
    expect(stepSummary({ type: 'key', key: 'home' })).toBe('按键 Home');
  });
  it('match summary', () => {
    expect(matchSummary({ deviceIds: [1, 2] })).toBe('指定 2 台');
    expect(matchSummary({ tags: ['5G'], minSdk: 26, count: 5 })).toBe('标签 5G，SDK 26~… 取 5 台');
    expect(matchSummary({})).toBe('全部设备');
  });
  it('一键转无线：只挑在线且 USB 线连的设备', () => {
    expect(isUsbDevice({ adbSerial: 'R58M123ABC' })).toBe(true);
    expect(isUsbDevice({ adbSerial: '192.168.1.42:5555' })).toBe(false);
    expect(isUsbDevice({ adbSerial: 'adb-R58M-x._adb-tls-connect._tcp' })).toBe(false);
    expect(isUsbDevice({ adbSerial: '' })).toBe(false);
    const list = [
      { id: 1, status: 'idle', adbSerial: 'USB1' },
      { id: 2, status: 'offline', adbSerial: 'USB2' },
      { id: 3, status: 'idle', adbSerial: '10.0.0.3:5555' },
      { id: 4, status: 'leased', adbSerial: 'USB4' },
    ];
    expect(usbConvertible(list).map((d) => d.id)).toEqual([1, 4]);
  });
});
