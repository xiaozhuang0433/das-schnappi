import type { IconName } from '@/types/icon';

/** 顶部菜单的一项 */
export interface NavItem {
  /** 路由的 meta.nav 用它标记当前页，顶栏据此高亮 */
  key: string;
  label: string;
  to: string;
  icon: IconName;
  /** 还没有实现的功能：顶栏的菜单项上带一个小圆点，页面是占位页 */
  pending?: boolean;
  /** 占位页上的说明 */
  description?: string;
}

/**
 * 顶部菜单：概览在前，其后是各个功能模块。
 * 菜单、路由、占位页的标题与说明都从这里取，改一处即可。
 */
export const TOP_NAV: NavItem[] = [
  { key: 'overview', label: '概览', to: '/', icon: 'grid' },
  {
    key: 'upstreams',
    label: '上游',
    to: '/upstreams',
    icon: 'upstream',
    pending: true,
    description: '管理接入网关的 AI 服务（Ollama、vLLM、各类云服务）：地址、鉴权、模型清单与健康状态。',
  },
  {
    key: 'routes',
    label: '路由',
    to: '/routes',
    icon: 'route',
    pending: true,
    description: '把调用方使用的模型名指向上游模型，并设置负载均衡与故障转移。',
  },
  {
    key: 'rules',
    label: '转换规则',
    to: '/rules',
    icon: 'rules',
    pending: true,
    description: '查看和管理消息体结构转换规则：内置规则、覆盖配置，以及每次请求命中了哪些规则。',
  },
];
