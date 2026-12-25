import { jsonBody, requestJson } from '@/api/http';
import type {
  ModelFamily,
  RuleOverride,
  TransformPreview,
  TransformRecord,
  TransformRule,
  TransformRules,
} from '@/types/rules';

/** 规则库与模型家族 */
export function fetchRules(): Promise<TransformRules> {
  return requestJson<TransformRules>('/api/v1/rules');
}

/**
 * 设置对一条内置规则的覆盖（关闭它，或者追加、排除模型），之后的请求马上按它转换。
 * 三项都和默认一样时等于恢复默认。返回这条规则现在的状态
 */
export function setRuleOverride(ruleId: string, override: RuleOverride): Promise<TransformRule> {
  return requestJson<TransformRule>(
    `/api/v1/rules/${encodeURIComponent(ruleId)}`,
    jsonBody('PUT', override),
  );
}

/** 设置归到某个模型家族名下的模型，一个都不给时等于恢复默认。返回这个家族现在的状态 */
export function setFamilyModels(familyId: string, models: string[]): Promise<ModelFamily> {
  return requestJson<ModelFamily>(
    `/api/v1/rules/families/${encodeURIComponent(familyId)}`,
    jsonBody('PUT', { models }),
  );
}

/**
 * 拿一个对话请求试一次结构转换，不调用上游。body 的写法与 /v1/chat/completions 的请求体相同
 * （目前只需要 model 和 messages），返回转换之后的消息和改动说明
 */
export function previewTransform(body: unknown): Promise<TransformPreview> {
  return requestJson<TransformPreview>('/api/v1/rules/preview', jsonBody('POST', body));
}

/** 最近的转换记录，最新的在前 */
export function fetchTransformRecords(): Promise<{ records: TransformRecord[] }> {
  return requestJson<{ records: TransformRecord[] }>('/api/v1/rules/records');
}
