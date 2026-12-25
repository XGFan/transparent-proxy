import { render } from 'preact';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiContext } from '../lib/api/context';
import type { ApiClient, EditableConfig } from '../lib/api/client';
import { SettingsCard } from './SettingsCard';

const sampleConfig: EditableConfig = {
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
};

async function flush() {
  for (let i = 0; i < 4; i++) {
    await new Promise(resolve => setTimeout(resolve, 10));
  }
}

function makeMockApi(): ApiClient {
  return {
    getConfig: vi.fn().mockResolvedValue(sampleConfig),
    updateConfig: vi.fn().mockImplementation(async (cfg: EditableConfig) => cfg),
    refreshRoute: vi.fn().mockResolvedValue(undefined),
  } as unknown as ApiClient;
}

describe('SettingsCard', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
    vi.restoreAllMocks();
  });

  it('健康检查开关通过 aria-labelledby 同时关联「健康检查」与「启用」', async () => {
    const host = document.createElement('div');
    document.body.appendChild(host);

    render(
      <ApiContext.Provider value={makeMockApi()}>
        <SettingsCard />
      </ApiContext.Provider>,
      host,
    );
    await flush();

    const switches = host.querySelectorAll<HTMLInputElement>('input[type="checkbox"][role="switch"]');
    expect(switches.length).toBeGreaterThanOrEqual(1);
    const healthSwitch = switches[0]!;
    const labelledBy = healthSwitch.getAttribute('aria-labelledby');
    expect(labelledBy).toBeTruthy();

    const labelText = labelledBy!
      .split(/\s+/)
      .map(id => document.getElementById(id)?.textContent?.trim() ?? '')
      .join(' ');
    expect(labelText).toContain('健康检查');
    expect(labelText).toContain('启用');
  });

  it('在 Shadow DOM 内切换编辑态（编辑 → 取消 / 保存）时焦点不会丢失到 document.body', async () => {
    const container = document.createElement('div');
    document.body.appendChild(container);
    const shadow = container.attachShadow({ mode: 'open' });
    const mount = document.createElement('div');
    shadow.appendChild(mount);

    const api = makeMockApi();
    render(
      <ApiContext.Provider value={api}>
        <SettingsCard />
      </ApiContext.Provider>,
      mount,
    );
    await flush();

    const editBtn = Array.from(shadow.querySelectorAll('button')).find(b => b.textContent?.trim() === '编辑')!;
    expect(editBtn).toBeTruthy();

    // 进入编辑态：焦点应移入首个已启用的设置输入框
    editBtn.focus();
    editBtn.click();
    await flush();

    const firstInput = shadow.querySelector<HTMLInputElement>('input[type="text"]')!;
    expect(firstInput.disabled).toBe(false);
    expect(shadow.activeElement).toBe(firstInput);

    // 点「取消」退出编辑态：焦点应回到「编辑」按钮
    const cancelBtn = Array.from(shadow.querySelectorAll('button')).find(b => b.textContent?.trim() === '取消')!;
    cancelBtn.focus();
    cancelBtn.click();
    await flush();

    const editBtnAfterCancel = Array.from(shadow.querySelectorAll('button')).find(b => b.textContent?.trim() === '编辑')!;
    expect(shadow.activeElement).toBe(editBtnAfterCancel);

    // 再次进入编辑态并点「保存」：焦点应回到「编辑」按钮
    editBtnAfterCancel.click();
    await flush();
    expect(shadow.activeElement).toBe(shadow.querySelector<HTMLInputElement>('input[type="text"]'));

    const saveBtn = Array.from(shadow.querySelectorAll('button')).find(b => b.textContent?.trim() === '保存')!;
    saveBtn.focus();
    saveBtn.click();
    await flush();

    const editBtnAfterSave = Array.from(shadow.querySelectorAll('button')).find(b => b.textContent?.trim() === '编辑')!;
    expect(shadow.activeElement).toBe(editBtnAfterSave);
    expect(api.updateConfig).toHaveBeenCalledTimes(1);
  });
});
