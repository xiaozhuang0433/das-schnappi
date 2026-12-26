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
  /**
   * 一句话说明：概览页的模块清单里显示；还没有实现的模块，占位页上也显示它
   */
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
    description: '接入网关的 AI 服务：在这里添加、修改、删除上游，查看是否连得上、有哪些模型。',
  },
  {
    key: 'routes',
    label: '路由',
    to: '/routes',
    icon: 'route',
    description: '给调用方一个固定的模型名，把它指到上游那边的模型上；多个目标按权重分担请求，出了问题换下一个。',
  },
  {
    key: 'rules',
    label: '转换规则',
    to: '/rules',
    icon: 'rules',
    description:
      '对话请求发给上游之前的消息体结构转换规则：可以关闭规则、调整对哪些模型生效，还能拿一个请求试一试。',
  },
  {
    key: 'keys',
    label: '调用密钥',
    to: '/keys',
    icon: 'key',
    description: '调用网关对外的接口（/v1/… 下的，和 Ollama 写法的 /api/chat 这些）用的密钥：在这里创建、删除，立即生效。',
  },
  {
    key: 'accounts',
    label: '登录账号',
    to: '/accounts',
    icon: 'user',
    description: '登录控制台用的账号：添加、重置密码、删除，修改自己的密码。',
  },
];
