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
});
