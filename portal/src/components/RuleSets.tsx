import type { RuleSetView } from '../lib/api/client';

// 输入提示按集合的元素类型给，后端按同一类型校验。
const INPUT_HINT: Record<string, string> = {
  ipv4_addr: 'IPv4 / CIDR / 区间',
  ipv6_addr: 'IPv6 / 前缀 / 区间',
  ether_addr: 'MAC 地址',
};

function inputHint(type: string): string {
  return INPUT_HINT[type] ?? 'IP / CIDR / 区间';
}

interface RuleFeedback {
  loading: boolean;
  error: string | null;
  success: string | null;
}

interface RuleSetsProps {
  rules: RuleSetView[] | undefined;
  drafts: Record<string, string>;
  feedback: RuleFeedback;
  onDraftChange: (setName: string, value: string) => void;
  onAdd: (setName: string) => void;
  onRemove: (setName: string, ip: string) => void;
  onClearFeedback: () => void;
}

export function RuleSets({ rules, drafts, feedback, onDraftChange, onAdd, onRemove, onClearFeedback }: RuleSetsProps) {
  return (
    // 区块直接排在页面上，不套外层大卡（§6）；每个 set 一张子卡。
    <section className="section">
      <div className="section-head">
        <h2 className="section-title">规则集</h2>
      </div>

      <div aria-live="polite" aria-atomic="true">
        {(feedback.loading || feedback.success) && (
          <div
            role="status"
            className={`notice ${feedback.success ? 'notice-ok' : ''}`}
          >
            {feedback.loading && <span>处理中...</span>}
            {feedback.success && <span>{feedback.success}</span>}
            {!feedback.loading && (
              <button type="button" className="secondary outline btn-inline" onClick={onClearFeedback} aria-label="关闭">×</button>
            )}
          </div>
        )}
      </div>
      <div aria-live="assertive" aria-atomic="true">
        {feedback.error && (
          <div role="alert" className="notice notice-err">
            <span>{feedback.error}</span>
            <button type="button" className="secondary outline btn-inline" onClick={onClearFeedback} aria-label="关闭">×</button>
          </div>
        )}
      </div>

      <div className="grid-cards">
        {rules?.map(set => (
          <article key={set.name}>
            <header>
              <span>{set.name}</span>
              <span className="head-note">
                <span className="badge">{set.type || '未知类型'}</span>
                {set.elems?.length ?? 0} 条
              </span>
            </header>

            {set.error ? (
              <div className="notice notice-err" role="alert">{set.error}</div>
            ) : (
              <>
                {set.elems && set.elems.length > 0 ? (
                  <ul className="rule-list">
                    {set.elems.map((elem, idx) => (
                      <li key={`${set.name}-${elem}-${idx}`}>
                        {/* 地址 / MAC 是数据标识，走 code 样式（§3/§9） */}
                        <span className="code">{elem}</span>
                        <button
                          type="button"
                          className="outline btn-danger"
                          onClick={() => onRemove(set.name, elem)}
                          disabled={feedback.loading}
                          aria-label={`删除规则 ${elem}`}
                        >
                          删除
                        </button>
                      </li>
                    ))}
                  </ul>
                ) : (
                  <div className="empty">
                    <p>暂无规则</p>
                    <p>在下方填入{inputHint(set.type)}后添加一条</p>
                  </div>
                )}

                {/* 顶标签（§10）：placeholder 只说格式，不能当标签用 */}
                <label className="rule-add-label">添加规则</label>
                <div className="rule-add">
                  <input
                    type="text"
                    placeholder={inputHint(set.type)}
                    value={drafts[set.name] || ''}
                    onInput={e => onDraftChange(set.name, (e.target as HTMLInputElement).value)}
                    disabled={feedback.loading}
                    aria-label={`向 ${set.name} 添加规则`}
                  />
                  <button
                    type="button"
                    onClick={() => onAdd(set.name)}
                    disabled={!drafts[set.name] || feedback.loading}
                  >
                    添加
                  </button>
                </div>
              </>
            )}
          </article>
        ))}
      </div>
    </section>
  );
}
