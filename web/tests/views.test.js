import { describe, it, expect } from 'vitest';
import { stepSummary } from '../src/views/groupctl/GroupControl.js';
import { matchSummary } from '../src/views/jobs/JobList.js';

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
});
