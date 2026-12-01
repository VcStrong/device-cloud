import { get, post, del } from './http.js';
export const listReservations = (q) => get('/reservations', q);
export const createReservation = (deviceId, startAt, endAt) => post('/reservations', { deviceId, startAt, endAt });
export const cancelReservation = (id) => del(`/reservations/${id}`);
