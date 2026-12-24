import { requestJson } from '@/api/http';
import type { SystemInfo } from '@/types/system';

/** 网关自身的信息（版本、启动时间、监听地址等），概览页用 */
export function fetchSystemInfo(): Promise<SystemInfo> {
  return requestJson<SystemInfo>('/api/v1/system/info');
}
