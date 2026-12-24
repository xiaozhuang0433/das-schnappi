import { jsonBody, requestJson } from '@/api/http';
import type { TransformPreview, TransformRecord, TransformRules } from '@/types/rules';

/** 规则库与模型家族 */
export function fetchRules(): Promise<TransformRules> {
  return requestJson<TransformRules>('/api/v1/rules');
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
