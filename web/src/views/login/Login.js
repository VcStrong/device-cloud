import { h } from '../../lib/dom.js';
import { login } from '../../api/auth.js';
import { session } from '../../lib/session.js';
import { go } from '../../lib/router.js';

// 登录页（REQ-001）：成功跳设备墙或原路径；密码错提示「账号或密码错误」；锁定时展示服务端原因
export function LoginView(el, { query }) {
  const err = h('p.form-err', { role: 'alert' });
  const user = h('input', { name: 'username', autocomplete: 'username', placeholder: '账号', required: true });
  const pwd = h('input', { name: 'password', type: 'password', autocomplete: 'current-password', placeholder: '密码', required: true });
  const btn = h('button.btn.btn-primary.btn-block', { type: 'submit' }, '登录');
  const form = h('form.login-card', {
    onsubmit: async (e) => {
      e.preventDefault();
      err.textContent = '';
      if (!user.value.trim() || !pwd.value) { err.textContent = '请输入账号和密码'; return; }
      btn.disabled = true; btn.textContent = '登录中…';
      try {
        const res = await login(user.value.trim(), pwd.value);
        session.set(res.token, res.user);
        const to = query.get('redirect');
        go(to && to.startsWith('/') && !to.startsWith('/login') ? to : '/devices');
      } catch (ex) {
        // 服务端 message 已是中文（账号或密码错误 / 已锁定 N 分钟）
        err.textContent = ex.message || '账号或密码错误';
        btn.disabled = false; btn.textContent = '登录';
        pwd.select();
      }
    },
  },
  h('h1', '群测平台'),
  h('p.muted', '手机真机远程控制 · 群控 · 自动化测试'),
  h('label.field', h('span', '账号'), user),
  h('label.field', h('span', '密码'), pwd),
  err, btn,
  query.get('redirect') ? h('p.muted.small', '登录已失效，请重新登录') : null);
  el.append(h('div.login-page', form));
  user.focus();
}
