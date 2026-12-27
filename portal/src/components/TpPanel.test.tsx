import { render } from 'preact';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { ApiClient, EditableConfig, RuleOperationData, StatusData, SyncData } from '../lib/api/client';
import { ApiContext } from '../lib/api/context';
import { TpPanel } from './TpPanel';

function deferred<T>() {
  let resolve!: (v: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

/** 等 preact 跑完 effect（走 requestAnimationFrame）并完成 promise 触发的重渲染。 */
async function flush() {
  for (let i = 0; i < 4; i++) {
    await new Promise(r => setTimeout(r, 25));
  }
}

function makeStatus(overrides?: Partial<StatusData>): StatusData {
  return {
    proxy: { enabled: true, status: 'running' },
    checker: {
      enabled: true,
      running: true,
      status: 'up',
      consecutiveFailures: 0,
      lastCheck: '2026-01-01T00:00:00Z',
      lastError: '',
    },
    rules: {
      sets: ['direct_src', 'proxy_dst'],
      rules: [
        { name: 'direct_src', type: 'ipv4_addr', elems: ['192.168.1.10'] },
        { name: 'proxy_dst', type: 'ipv4_addr', elems: [] },
      ],
    },
    ...overrides,
  };
}

function makeConfig(overrides?: Partial<EditableConfig>): EditableConfig {
  return {
    listen: ':1444',
    proxy: {
      lan_interface: 'br-lan',
      default_port: 1081,
      forced_port: 1082,
      self_mark: 255,
    },
    checker: {
      enabled: true,
      method: 'HEAD',
      url: 'https://www.google.com/generate_204',
      timeout: '5s',
      failure_threshold: 3,
      interval: '30s',
      on_failure: 'disable',
    },
    chnroute: {
      auto_refresh: true,
      refresh_interval: '24h',
    },
    ...overrides,
  };
}

function createMockApi(overrides?: Partial<ApiClient>) {
  return {
    getStatus: vi.fn().mockResolvedValue(makeStatus()),
    getRules: vi.fn(),
    addRule: vi.fn(),
    removeRule: vi.fn(),
    syncRules: vi.fn(),
    refreshRoute: vi.fn().mockResolvedValue(undefined),
    getChecker: vi.fn(),
    updateChecker: vi.fn(),
    updateProxy: vi.fn(),
    getConfig: vi.fn().mockResolvedValue(makeConfig()),
    updateConfig: vi.fn(),
    ...overrides,
  } satisfies ApiClient;
}

function findButton(root: ParentNode, label: string): HTMLButtonElement {
  const btn = Array.from(root.querySelectorAll('button')).find(b => b.textContent?.trim() === label);
  if (!btn) {
    throw new Error(`button not found: ${label}`);
  }
  return btn;
}

describe('TpPanel 就地规则补丁与并发配置加载', () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    document.body.innerHTML = '';
    host = document.createElement('div');
    document.body.appendChild(host);
  });

  it('挂载时并发发起 GET /status 与 GET /config（不等 status 返回）', async () => {
    const statusDef = deferred<StatusData>();
    const configDef = deferred<EditableConfig>();
    const api = createMockApi({
      getStatus: vi.fn(() => statusDef.promise),
      getConfig: vi.fn(() => configDef.promise),
    });

    render(<ApiContext.Provider value={api}><TpPanel /></ApiContext.Provider>, host);
    await flush();

    // 两个请求都已在 status 返回前发出
    expect(api.getStatus).toHaveBeenCalledTimes(1);
    expect(api.getConfig).toHaveBeenCalledTimes(1);
    expect(host.textContent).toContain('加载中...');

    // status 先到时，SettingsCard 保持 null 占位
    statusDef.resolve(makeStatus());
    await flush();
    expect(host.textContent).not.toContain('系统设置');
    expect(host.textContent).toContain('规则集');

    // config 到达后渲染系统设置，不再额外请求
    configDef.resolve(makeConfig());
    await flush();
    expect(host.textContent).toContain('系统设置');
    expect(api.getConfig).toHaveBeenCalledTimes(1);
    expect(api.getStatus).toHaveBeenCalledTimes(1);
  });

  it('添加规则就地更新目标集合、清空输入框、显示提示且不额外调用 getStatus', async () => {
    const addResult: RuleOperationData = {
      set: 'direct_src',
      ip: '192.168.1.20',
      rule: { name: 'direct_src', type: 'ipv4_addr', elems: ['192.168.1.10', '192.168.1.20'] },
      operation: { action: 'add', result: 'applied' },
    };
    const api = createMockApi({
      addRule: vi.fn().mockResolvedValue(addResult),
    });

    render(<ApiContext.Provider value={api}><TpPanel /></ApiContext.Provider>, host);
    await flush();
    expect(api.getStatus).toHaveBeenCalledTimes(1);

    const input = host.querySelector<HTMLInputElement>('input[aria-label="向 direct_src 添加规则"]')!;
    input.value = '192.168.1.20';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    await flush();

    const card = input.closest('article')!;
    findButton(card, '添加').click();
    await flush();

    expect(api.addRule).toHaveBeenCalledTimes(1);
    expect(api.addRule).toHaveBeenCalledWith({ set: 'direct_src', ip: '192.168.1.20' });
    expect(api.getStatus).toHaveBeenCalledTimes(1);
    expect(host.textContent).toContain('192.168.1.20');
    expect(host.textContent).toContain('已添加 192.168.1.20 到 direct_src');
    expect(input.value).toBe('');
  });

  it('删除规则就地更新目标集合、显示提示且不额外调用 getStatus', async () => {
    const removeResult: RuleOperationData = {
      set: 'direct_src',
      ip: '192.168.1.10',
      rule: { name: 'direct_src', type: 'ipv4_addr', elems: [] },
      operation: { action: 'remove', result: 'applied' },
    };
    const api = createMockApi({
      removeRule: vi.fn().mockResolvedValue(removeResult),
    });

    render(<ApiContext.Provider value={api}><TpPanel /></ApiContext.Provider>, host);
    await flush();
    expect(api.getStatus).toHaveBeenCalledTimes(1);

    host.querySelector<HTMLButtonElement>('button[aria-label="删除规则 192.168.1.10"]')!.click();
    await flush();

    expect(api.removeRule).toHaveBeenCalledTimes(1);
    expect(api.removeRule).toHaveBeenCalledWith({ set: 'direct_src', ip: '192.168.1.10' });
    expect(api.getStatus).toHaveBeenCalledTimes(1);
    expect(host.querySelector('button[aria-label="删除规则 192.168.1.10"]')).toBeNull();
    expect(host.textContent).toContain('已从 direct_src 移除 192.168.1.10');
  });

  it('同步规则用 results 更新全部集合、显示提示且不额外调用 getStatus', async () => {
    const syncResult: SyncData = {
      synced: ['direct_src', 'proxy_dst'],
      results: [
        {
          rule: { name: 'direct_src', type: 'ipv4_addr', elems: ['10.0.0.1'] },
          operation: { action: 'sync', result: 'applied', output: '' },
        },
        {
          rule: { name: 'proxy_dst', type: 'ipv4_addr', elems: ['1.1.1.1'] },
          operation: { action: 'sync', result: 'applied', output: '' },
        },
      ],
    };
    const api = createMockApi({
      syncRules: vi.fn().mockResolvedValue(syncResult),
    });

    render(<ApiContext.Provider value={api}><TpPanel /></ApiContext.Provider>, host);
    await flush();
    expect(api.getStatus).toHaveBeenCalledTimes(1);

    findButton(host, '同步规则').click();
    await flush();

    expect(api.syncRules).toHaveBeenCalledTimes(1);
    expect(api.getStatus).toHaveBeenCalledTimes(1);
    expect(host.textContent).toContain('10.0.0.1');
    expect(host.textContent).toContain('1.1.1.1');
    expect(host.textContent).not.toContain('192.168.1.10');
    expect(host.textContent).toContain('规则同步完成');
  });

  it('在途 refresh 晚于规则变更或代理切换到达时，不会覆盖补丁状态', async () => {
    const initial = makeStatus();
    const staleRefresh = deferred<StatusData>();
    const getStatus = vi.fn<() => Promise<StatusData>>()
      .mockResolvedValueOnce(initial)
      .mockImplementationOnce(() => staleRefresh.promise);

    const addResult: RuleOperationData = {
      set: 'direct_src',
      ip: '192.168.1.99',
      rule: { name: 'direct_src', type: 'ipv4_addr', elems: ['192.168.1.10', '192.168.1.99'] },
      operation: { action: 'add', result: 'applied' },
    };
    const api = createMockApi({
      getStatus,
      addRule: vi.fn().mockResolvedValue(addResult),
      updateProxy: vi.fn().mockResolvedValue({ enabled: false, status: 'stopped' }),
    });

    render(<ApiContext.Provider value={api}><TpPanel /></ApiContext.Provider>, host);
    await flush();

    // 手动点「刷新」发起一个慢 GET /status
    findButton(host, '刷新').click();
    await flush();
    expect(getStatus).toHaveBeenCalledTimes(2);

    // 慢刷新未返回前，用户添加规则并关闭代理
    const input = host.querySelector<HTMLInputElement>('input[aria-label="向 direct_src 添加规则"]')!;
    input.value = '192.168.1.99';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    await flush();
    findButton(input.closest('article')!, '添加').click();
    await flush();

    const proxySwitch = host.querySelector<HTMLInputElement>('input[type="checkbox"][role="switch"]')!;
    proxySwitch.click();
    await flush();

    expect(host.textContent).toContain('192.168.1.99');
    expect(proxySwitch.checked).toBe(false);

    // 旧 refresh 此时返回：不得回滚新规则和代理关闭状态
    staleRefresh.resolve(makeStatus());
    await flush();
    expect(host.textContent).toContain('192.168.1.99');
    expect(proxySwitch.checked).toBe(false);
  });

  it('系统设置支持编辑、取消与保存，并将保存结果同步到共享配置', async () => {
    const updated = makeConfig({
      proxy: { lan_interface: 'br-lan2', default_port: 1081, forced_port: 1082, self_mark: 255 },
    });
    const api = createMockApi({
      updateConfig: vi.fn().mockResolvedValue(updated),
    });

    render(<ApiContext.Provider value={api}><TpPanel /></ApiContext.Provider>, host);
    await flush();

    const findLanInput = () => {
      const label = Array.from(host.querySelectorAll('label.field'))
        .find(el => el.textContent?.includes('LAN 接口'));
      return label?.querySelector<HTMLInputElement>('input') ?? null;
    };

    findButton(host, '编辑').click();
    await flush();

    const lanInput = findLanInput()!;
    expect(lanInput.value).toBe('br-lan');
    lanInput.value = 'br-temp';
    lanInput.dispatchEvent(new Event('input', { bubbles: true }));
    await flush();

    // 取消应还原
    findButton(host, '取消').click();
    await flush();
    expect(findLanInput()!.value).toBe('br-lan');

    // 再次编辑并保存
    findButton(host, '编辑').click();
    await flush();
    const lanInput2 = findLanInput()!;
    lanInput2.value = 'br-lan2';
    lanInput2.dispatchEvent(new Event('input', { bubbles: true }));
    await flush();

    findButton(host, '保存').click();
    await flush();

    expect(api.updateConfig).toHaveBeenCalledTimes(1);
    expect(host.textContent).toContain('配置已保存（部分更改需重启生效）');
    expect(findLanInput()!.value).toBe('br-lan2');
  });
});
