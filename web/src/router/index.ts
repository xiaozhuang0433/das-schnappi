import { createRouter, createWebHistory } from 'vue-router';
import AccountsPage from '@/pages/AccountsPage.vue';
import AppShell from '@/layouts/AppShell.vue';
import APIKeysPage from '@/pages/APIKeysPage.vue';
import LoginPage from '@/pages/LoginPage.vue';
import ModulePlaceholderPage from '@/pages/ModulePlaceholderPage.vue';
import NotFoundPage from '@/pages/NotFoundPage.vue';
import OverviewPage from '@/pages/OverviewPage.vue';
import RoutesPage from '@/pages/RoutesPage.vue';
import RulesPage from '@/pages/RulesPage.vue';
import UpstreamsPage from '@/pages/UpstreamsPage.vue';
import { ensureSession } from '@/composables/useSession';
import { TOP_NAV } from '@/utils/nav';

declare module 'vue-router' {
  interface RouteMeta {
    /** 当前页对应的顶部菜单项（TOP_NAV 的 key），顶栏据此高亮 */
    nav?: string;
    /** 页面标题，显示在浏览器标签页上 */
    title?: string;
    /** 一句话说明：概览页的模块清单里显示；还没有实现的模块，占位页上也显示它 */
    description?: string;
    /** 不需要登录就能访问的页面（登录页） */
    public?: boolean;
  }
}

// 还没有实现的功能模块统一指向占位页；地址、标题、说明都取自 TOP_NAV。
// 某个模块开始做的时候：写好页面组件，在这里用它替换掉对应的那条占位路由，并把 TOP_NAV 里的 pending 去掉
const placeholderRoutes = TOP_NAV.filter((item) => item.pending).map((item) => ({
  path: item.to.slice(1),
  name: item.key,
  component: ModulePlaceholderPage,
  meta: { nav: item.key, title: item.label, description: item.description },
}));

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    {
      path: '/login',
      name: 'login',
      component: LoginPage,
      meta: { public: true, title: '登录' },
    },
    {
      path: '/',
      component: AppShell,
      children: [
        {
          path: '',
          name: 'overview',
          component: OverviewPage,
          meta: { nav: 'overview', title: '概览' },
        },
        {
          path: 'upstreams',
          name: 'upstreams',
          component: UpstreamsPage,
          meta: { nav: 'upstreams', title: '上游' },
        },
        {
          path: 'routes',
          name: 'routes',
          component: RoutesPage,
          meta: { nav: 'routes', title: '路由' },
        },
        {
          path: 'rules',
          name: 'rules',
          component: RulesPage,
          meta: { nav: 'rules', title: '转换规则' },
        },
        {
          path: 'keys',
          name: 'keys',
          component: APIKeysPage,
          meta: { nav: 'keys', title: '调用密钥' },
        },
        {
          path: 'accounts',
          name: 'accounts',
          component: AccountsPage,
          meta: { nav: 'accounts', title: '登录账号' },
        },
        ...placeholderRoutes,
        {
          path: ':pathMatch(.*)*',
          name: 'not-found',
          component: NotFoundPage,
          meta: { title: '页面不存在' },
        },
      ],
    },
  ],
  scrollBehavior: () => ({ top: 0 }),
});

router.beforeEach(async (to) => {
  if (to.meta.public) return true;
  // 每次切页都向服务端确认一次登录态（不在前端缓存）。服务端没有启用登录时它总是放行
  const ok = await ensureSession();
  if (!ok) {
    return { path: '/login', query: { next: to.fullPath } };
  }
  return true;
});

router.afterEach((to) => {
  document.title = to.meta.title ? `${to.meta.title} · das-schnappi` : 'das-schnappi';
});
