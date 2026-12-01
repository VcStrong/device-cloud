import { h } from '../lib/dom.js';
import { STATUS_TEXT } from '../lib/format.js';
export const statusDot = (status, text) =>
  h(`span.status.status-${status}`, h('i.dot'), text ?? (STATUS_TEXT[status] || status));
