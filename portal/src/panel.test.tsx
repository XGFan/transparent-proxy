import { beforeEach, describe, expect, it, vi } from 'vitest';
import './panel';
import { defineJoyElement } from './wc/define';

/** 等待 preact 跑完 effect（走 requestAnimationFrame）并完成由 promise 触发的重渲染。 */
async function flush() {
  for (let i = 0; i < 4; i++) {
    await new Promise(resolve => setTimeout(resolve, 25));
  }
}

describe('面板 custom element', () => {
  beforeEach(() => {
    localStorage.clear();
    document.body.innerHTML = '';
    vi.restoreAllMocks();
  });

  it('注册 tp-card 与 tp-panel', () => {
    expect(customElements.get('tp-card')).toBeTypeOf('function');
    expect(customElements.get('tp-panel')).toBeTypeOf('function');
  });

  it('重复注册同名元素不抛错（bundle 被加载两次的场景）', () => {
    const first = customElements.get('tp-panel');
    expect(() => defineJoyElement('tp-panel', () => null)).not.toThrow();
    expect(customElements.get('tp-panel')).toBe(first);
  });

  it('挂载时读 api-base 并在 open shadow root 内渲染，样式全部内联', async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(
      JSON.stringify({ code: 'ok', message: 'ok', data: { proxy: { enabled: true, status: 'running' }, checker: { enabled: false, running: false, status: 'unknown', consecutiveFailures: 0, lastCheck: '', lastError: '' }, rules: { sets: [], rules: [] } } }),
      { status: 200, headers: { 'Content-Type': 'application/json' } }
    ));
    vi.stubGlobal('fetch', fetchMock);

    const el = document.createElement('tp-card');
    el.setAttribute('api-base', '/tp/api');
    document.body.appendChild(el);
    await flush();

    expect(el.shadowRoot).not.toBeNull();
    expect(el.shadowRoot!.querySelector('style')?.textContent).toContain('.pico');
    expect(el.shadowRoot!.querySelector('.pico')).not.toBeNull();
    expect(fetchMock.mock.calls[0]![0]).toBe('/tp/api/status');
  });

  it('401 时面板内渲染 key 输入界面（首次无 key 不显示错误）', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(
      JSON.stringify({ code: 'unauthorized', message: 'invalid or missing api key', data: {} }),
      { status: 401, headers: { 'Content-Type': 'application/json' } }
    )));

    const el = document.createElement('tp-panel');
    document.body.appendChild(el);
    await flush();

    const input = el.shadowRoot!.querySelector('input[name="apiKey"]');
    expect(input).not.toBeNull();
    expect(input!.getAttribute('aria-invalid')).toBeNull();
    expect(el.shadowRoot!.querySelector('#tp-api-key-error')).toBeNull();
  });

  it('已存或提交无效 API Key 返回 401/403 时显示 role="alert" 错误并关联输入框', async () => {
    localStorage.setItem('tp.apiKey', 'bad-key');
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(
      JSON.stringify({ code: 'unauthorized', message: 'invalid api key', data: {} }),
      { status: 403, headers: { 'Content-Type': 'application/json' } }
    )));

    const el = document.createElement('tp-panel');
    document.body.appendChild(el);
    await flush();

    const input = el.shadowRoot!.querySelector('input[name="apiKey"]');
    const alert = el.shadowRoot!.querySelector('[role="alert"]');
    const errorEl = el.shadowRoot!.querySelector('#tp-api-key-error');

    expect(input).not.toBeNull();
    expect(alert).not.toBeNull();
    expect(errorEl).not.toBeNull();
    expect(errorEl!.textContent).toContain('API Key 无效');
    expect(input!.getAttribute('aria-invalid')).toBe('true');
    expect(input!.getAttribute('aria-describedby')).toBe('tp-api-key-error');
  });

  it('TpPanel 和 TpCard 渲染持久 live region 容器且加载/错误态带 ARIA 角色', async () => {
    const fetchMock = vi.fn().mockImplementation((url: string) => {
      if (url.endsWith('/config')) {
        return Promise.resolve(new Response(
          JSON.stringify({
            code: 'ok',
            message: 'ok',
            data: {
              listen: ':1444',
              proxy: { lan_interface: 'br-lan', default_port: 1081, forced_port: 1082, self_mark: 255 },
              checker: { enabled: false, method: 'HEAD', url: '', timeout: '3s', failure_threshold: 3, interval: '30s' },
              chnroute: { auto_refresh: false, refresh_interval: '24h' },
            },
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } }
        ));
      }
      return Promise.resolve(new Response(
        JSON.stringify({
          code: 'ok',
          message: 'ok',
          data: {
            proxy: { enabled: true, status: 'running' },
            checker: { enabled: false, running: false, status: 'unknown', consecutiveFailures: 0, lastCheck: '', lastError: '' },
            rules: { sets: [], rules: [] },
          },
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } }
      ));
    });
    vi.stubGlobal('fetch', fetchMock);

    const el = document.createElement('tp-panel');
    document.body.appendChild(el);
    await flush();

    expect(el.shadowRoot!.querySelector('[role="status"][aria-live="polite"]')).not.toBeNull();
    expect(el.shadowRoot!.querySelector('[role="alert"][aria-live="assertive"]')).not.toBeNull();
  });
});
