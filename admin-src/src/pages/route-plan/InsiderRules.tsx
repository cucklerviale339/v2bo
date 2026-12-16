import { count, insiderMode, normalizeInsider, numericSearch, routeParams, type Insider } from './model';
import { useReview } from './Review';

// The production editor has independent address and segmented-position fields.
// Preserve both inputs. Replacement and a non-empty global host are mutually
// exclusive in the unified router, so neither can be silently discarded.
export function ruleFromEditor(input: Insider): Insider {
  const host = String(input.host || '').trim();
  const hasExtras = input.extra_nodes.length > 0;
  const replace = input.extra_nodes_position !== 'before';
  if (host && hasExtras && replace) {
    throw new Error('覆盖原节点时请清空节点下发地址。若要同时使用指定地址和额外节点，请选择“置于原节点之前”。');
  }
  if (!host && !hasExtras) throw new Error('节点下发地址和额外节点至少填写一个');
  const rule = normalizeInsider(input, host ? 'host' : replace ? 'replace' : 'append');
  if (!hasExtras) rule.extra_nodes_position = replace ? 'replace' : 'before';
  return rule;
}

function summary(rule: Insider) {
  const mode = insiderMode(rule);
  const action = mode === 'host' ? (rule.exclude_independent ? '普通节点使用 ' : '全部节点使用 ') + rule.host :
    mode === 'replace' ? '覆盖原节点' : '原节点沿用原下发方式';
  const extras = rule.extra_nodes.length ? (mode === 'replace' ? '额外节点 ' : '前置节点 ') + count(rule.extra_nodes.length) + ' 个' : '';
  return [
    (rule.enabled ? '启用' : '停用') + (rule.id ? ' #' + rule.id : '') + ' ' + rule.name,
    action, extras, rule.exclude_independent ? '命中时隐藏独立节点' : '',
    rule.match_user_ids.length ? '指定用户 ' + count(rule.match_user_ids.length) + ' 人' : '',
    rule.match_user_id_ranges.length ? 'ID 范围 ' + count(rule.match_user_id_ranges.length) + ' 段' : '',
  ].filter(Boolean).join(' · ');
}

// The page owns the form and table for both modes. Only the transport and
// confirmation lifecycle differ after activation.
export function useInsiderPlan(path: string) {
  const { launch, dialog } = useReview();
  return {
    dialog,
    rule: numericSearch(routeParams(path).get('rule') || ''),
    save(input: Insider, done: () => void) {
      const insider = ruleFromEditor(input);
      launch({ action: 'insider', insider }, summary(insider), done);
    },
    drop(row: Insider, done: () => void) {
      launch({ action: 'insiderDelete', group: row.id }, '删除内鬼规则 #' + row.id + ' · ' + row.name, done);
    },
  };
}
export type InsiderPlan = ReturnType<typeof useInsiderPlan>;
