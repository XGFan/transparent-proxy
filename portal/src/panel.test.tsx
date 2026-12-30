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

  it('401 时面板内渲染 key 输入界面', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(
      JSON.stringify({ code: 'unauthorized', message: 'invalid or missing api key', data: {} }),
      { status: 401, headers: { 'Content-Type': 'application/json' } }
    )));

    const el = document.createElement('tp-panel');
    document.body.appendChild(el);
    await flush();

    const input = el.shadowRoot!.querySelector<HTMLInputElement>('input[name="apiKey"]')!;
    expect(input).not.toBeNull();
    expect(el.shadowRoot!.querySelector('.notice-err')).toBeNull();

    input.value = 'wrong';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    await flush();
    el.shadowRoot!.querySelector<HTMLButtonElement>('button[type="submit"]')!.click();
    await flush();
    expect(el.shadowRoot!.querySelector('.notice-err')?.textContent).toBe('API Key 不正确');
  });

  it('其他标签页写入 key 后，本页未提交的空表单继续输入不误报 key 不正确', async () => {
    vi.stubGlobal('fetch', vi.fn().mockImplementation((url: string, init?: RequestInit) => {
      const headers = (init?.headers ?? {}) as Record<string, string>;
      if (headers['X-Api-Key'] === 'good-key') {
        if (url.endsWith('/config')) {
          return Promise.resolve(new Response(
            JSON.stringify({
              code: 'ok',
              message: 'ok',
              data: {
                listen: ':1444',
                proxy: { lan_interface: 'br-lan', default_port: 1081, forced_port: 1082, self_mark: 255 },
                checker: { enabled: false, method: 'GET', url: 'https://example.com', timeout: '5s', failure_threshold: 3, interval: '30s' },
                chnroute: { auto_refresh: false, refresh_interval: '24h' },
              },
            }),
            { status: 200, headers: { 'Content-Type': 'application/json' } }
          ));
        }
        return Promise.resolve(new Response(
          JSON.stringify({ code: 'ok', message: 'ok', data: { proxy: { enabled: true, status: 'running' }, checker: { enabled: false, running: false, status: 'unknown', consecutiveFailures: 0, lastCheck: '', lastError: '' }, rules: { sets: [], rules: [] } } }),
          { status: 200, headers: { 'Content-Type': 'application/json' } }
        ));
      }
      return Promise.resolve(new Response(
        JSON.stringify({ code: 'unauthorized', message: 'invalid or missing api key', data: {} }),
        { status: 401, headers: { 'Content-Type': 'application/json' } }
      ));
    }));

    const tabA = document.createElement('tp-panel');
    const tabB = document.createElement('tp-panel');
    document.body.append(tabA, tabB);
    await flush();

    const inputA = tabA.shadowRoot!.querySelector<HTMLInputElement>('input[name="apiKey"]')!;
    const inputB = tabB.shadowRoot!.querySelector<HTMLInputElement>('input[name="apiKey"]')!;
    expect(tabA.shadowRoot!.querySelector('.notice-err')).toBeNull();
    expect(tabB.shadowRoot!.querySelector('.notice-err')).toBeNull();

    // 标签页 B 保存了有效 key，更新共享 localStorage
    inputB.value = 'good-key';
    inputB.dispatchEvent(new Event('input', { bubbles: true }));
    await flush();
    tabB.shadowRoot!.querySelector<HTMLButtonElement>('button[type="submit"]')!.click();
    await flush();
    expect(tabB.shadowRoot!.querySelector('input[name="apiKey"]')).toBeNull();
    expect(localStorage.getItem('tp.apiKey')).toBe('good-key');

    // 标签页 A 在未提交的情况下开始输入，不应触发错误提示
    inputA.value = 'draft';
    inputA.dispatchEvent(new Event('input', { bubbles: true }));
    await flush();
    expect(tabA.shadowRoot!.querySelector('.notice-err')).toBeNull();
  });

  it('无 key 请求在途时其他标签页写入 key，401 返回后仍展示空初始表单且不误报', async () => {
    let resolveTabA!: (res: Response) => void;
    vi.stubGlobal('fetch', vi.fn().mockImplementation(() => new Promise<Response>(r => {
      resolveTabA = r;
    })));

    const el = document.createElement('tp-panel');
    document.body.appendChild(el);
    await flush();

    // 请求已无 key 发出，此时另一标签页保存了 key
    localStorage.setItem('tp.apiKey', 'saved-by-other-tab');
    resolveTabA(new Response(
      JSON.stringify({ code: 'unauthorized', message: 'invalid or missing api key', data: {} }),
      { status: 401, headers: { 'Content-Type': 'application/json' } }
    ));
    await flush();

    const input = el.shadowRoot!.querySelector<HTMLInputElement>('input[name="apiKey"]')!;
    expect(input).not.toBeNull();
    expect(input.value).toBe('');
    expect(el.shadowRoot!.querySelector('.notice-err')).toBeNull();
  });

  it('本页请求携带 key 被拒后，即使其他标签页清空存储且正在输入，仍保留错误提示', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(
      JSON.stringify({ code: 'unauthorized', message: 'invalid or missing api key', data: {} }),
      { status: 401, headers: { 'Content-Type': 'application/json' } }
    )));

    const el = document.createElement('tp-panel');
    document.body.appendChild(el);
    await flush();

    const input = el.shadowRoot!.querySelector<HTMLInputElement>('input[name="apiKey"]')!;
    input.value = 'wrong';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    await flush();
    el.shadowRoot!.querySelector<HTMLButtonElement>('button[type="submit"]')!.click();
    await flush();
    expect(el.shadowRoot!.querySelector('.notice-err')?.textContent).toBe('API Key 不正确');

    // 模拟其他标签页清空存储，当前标签页继续输入尚未提交
    localStorage.removeItem('tp.apiKey');
    const retryInput = el.shadowRoot!.querySelector<HTMLInputElement>('input[name="apiKey"]')!;
    retryInput.value = 'next-try';
    retryInput.dispatchEvent(new Event('input', { bubbles: true }));
    await flush();
    expect(el.shadowRoot!.querySelector('.notice-err')?.textContent).toBe('API Key 不正确');
  });
});
