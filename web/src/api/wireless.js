// 无线连接 / 扫码注册接口（REQ-028）。
import { get, post, del } from './http.js';

export const listTokens = () => get('/wireless/tokens');
export const createToken = (body = {}) => post('/wireless/tokens', body);
export const revokeToken = (id) => del(`/wireless/tokens/${id}`);
/** 手机端控制程序上报注册（一次性令牌，公开接口）。 */
export const register = (body) => post('/wireless/register', body);
export const pair = (body) => post('/wireless/pair', body);
export const tcpip = (body) => post('/wireless/tcpip', body);
/** 设备墙勾选后一键转无线：只传 deviceIds，服务端自己解析设备号。 */
export const usbToWireless = (deviceIds, port = 5555) => post('/wireless/usb-to-wireless', { deviceIds, port });
export const listRemembered = () => get('/wireless/devices');
export const offlineRemembered = (id) => post(`/wireless/devices/${id}/offline`);
export const forgetRemembered = (id) => del(`/wireless/devices/${id}`);
export const discover = (timeout = 2000) => get('/wireless/discover', { timeout });
