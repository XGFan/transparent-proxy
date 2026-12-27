import { useCallback, useEffect, useRef, useState } from 'preact/hooks';
import { EditableConfig, errorText } from './api/client';
import { useApi } from './api/context';

/**
 * 拉取 /config 并暴露本地更新入口；仅 <tp-panel> 使用，与 useStatus 并发启动。
 *
 * 用 alive 守卫避免 401 门卫换掉子树（组件卸载）后的无效状态写入。
 */
export function useConfig() {
  const api = useApi();
  const [config, setConfigState] = useState<EditableConfig | null>(null);
  const [error, setError] = useState<string | null>(null);

  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => { alive.current = false; };
  }, []);

  useEffect(() => {
    let cancelled = false;
    setError(null);
    api.getConfig()
      .then(data => {
        if (!alive.current || cancelled) return;
        setConfigState(data);
      })
      .catch(err => {
        if (!alive.current || cancelled) return;
        setError(errorText(err, '加载配置失败'));
      });
    return () => { cancelled = true; };
  }, [api]);

  const setConfig = useCallback((next: EditableConfig) => {
    if (!alive.current) return;
    setConfigState(next);
    setError(null);
  }, []);

  return { config, error, setConfig };
}
