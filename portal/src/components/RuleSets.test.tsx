import { render } from 'preact';
import { describe, expect, it } from 'vitest';
import { RuleSets } from './RuleSets';

describe('RuleSets', () => {
  it('输入提示随集合类型变化', () => {
    const host = document.createElement('div');
    render(
      <RuleSets
        rules={[
          { name: 'direct_dst', type: 'ipv4_addr', elems: [] },
          { name: 'direct_dst6', type: 'ipv6_addr', elems: [] },
          { name: 'direct_src6', type: 'ether_addr', elems: [] },
        ]}
        drafts={{}}
        feedback={{ loading: false, error: null, success: null }}
        onDraftChange={() => {}}
        onAdd={() => {}}
        onRemove={() => {}}
        onClearFeedback={() => {}}
      />,
      host,
    );
    const hints = Array.from(host.querySelectorAll('input')).map(i => i.placeholder);
    expect(hints).toEqual(['IPv4 / CIDR / 区间', 'IPv6 / 前缀 / 区间', 'MAC 地址']);
  });

  it('每张卡片的添加规则标签与输入框通过唯一 id/htmlFor 关联，且添加按钮包含集合名', () => {
    const host = document.createElement('div');
    document.body.appendChild(host);
    render(
      <RuleSets
        rules={[
          { name: 'direct_dst', type: 'ipv4_addr', elems: [] },
          { name: 'proxy_dst', type: 'ipv4_addr', elems: [] },
        ]}
        drafts={{ direct_dst: '1.1.1.1', proxy_dst: '8.8.8.8' }}
        feedback={{ loading: false, error: null, success: null }}
        onDraftChange={() => {}}
        onAdd={() => {}}
        onRemove={() => {}}
        onClearFeedback={() => {}}
      />,
      host,
    );

    const labels = Array.from(host.querySelectorAll<HTMLLabelElement>('label.rule-add-label'));
    const inputs = Array.from(host.querySelectorAll<HTMLInputElement>('.rule-add input'));
    const buttons = Array.from(host.querySelectorAll<HTMLButtonElement>('.rule-add button'));

    expect(labels).toHaveLength(2);
    expect(inputs).toHaveLength(2);
    expect(buttons).toHaveLength(2);

    const ids = new Set(inputs.map(i => i.id));
    expect(ids.size).toBe(2);
    for (let i = 0; i < 2; i++) {
      expect(inputs[i]!.id).toBeTruthy();
      expect(labels[i]!.htmlFor).toBe(inputs[i]!.id);
      expect(labels[i]!.control).toBe(inputs[i]);
      expect(Array.from(inputs[i]!.labels ?? [])).toContain(labels[i]);
    }

    // 每个「添加」按钮的 aria-label 包含对应的集合名
    expect(buttons[0]!.getAttribute('aria-label')).toContain('direct_dst');
    expect(buttons[1]!.getAttribute('aria-label')).toContain('proxy_dst');

    host.remove();
  });
});
