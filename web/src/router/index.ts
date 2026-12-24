import { createRouter, createWebHistory } from 'vue-router';
import AppShell from '@/layouts/AppShell.vue';
import ModulePlaceholderPage from '@/pages/ModulePlaceholderPage.vue';
import NotFoundPage from '@/pages/NotFoundPage.vue';
import OverviewPage from '@/pages/OverviewPage.vue';
import UpstreamsPage from '@/pages/UpstreamsPage.vue';
import { TOP_NAV } from '@/utils/nav';

declare module 'vue-router' {
  interface RouteMeta {
    /** 当前页对应的顶部菜单项（TOP_NAV 的 key），顶栏据此高亮 */
    nav?: string;
    /** 页面标题，显示在浏览器标签页上 */
    title?: string;
    /** 占位页上的说明 */
    description?: string;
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

router.afterEach((to) => {
  document.title = to.meta.title ? `${to.meta.title} · das-schnappi` : 'das-schnappi';
});
