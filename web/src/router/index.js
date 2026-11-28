import { createRouter, createWebHistory } from 'vue-router';
import { useAuthStore } from '../store/auth';

const routes = [
    {
        path: '/login',
        name: 'Login',
        component: () => import('../views/LoginView.vue'),
        meta: { guest: true }
    },
    {
        path: '/login/callback',
        alias: '/login/fgf/callback',
        name: 'LoginCallback',
        component: () => import('../views/LoginCallbackView.vue'),
        meta: { guest: true }
    },
    {
        path: '/',
        component: () => import('../layout/MainLayout.vue'),
        children: [
            {
                path: '',
                name: 'Dashboard',
                component: () => import('../views/DashboardView.vue'),
            },
            {
                path: 'servers',
                name: 'Servers',
                component: () => import('../views/ServersView.vue'),
            },
            {
                path: 'servers/:id',
                name: 'ServerDetail',
                component: () => import('../views/ServerDetailView.vue'),
                props: route => ({
                    id: route.params.id,
                    display_name: route.query.display_name
                })
            },
            {
                path: 'mods',
                name: 'Mods',
                component: () => import('../views/ModsView.vue'),
            },
            {
                path: 'among-us',
                name: 'AmongUs',
                component: () => import('../views/AmongUsView.vue'),
            },
            {
                path: 'profile',
                name: 'Profile',
                component: () => import('../views/ProfileView.vue'),
            },
            {
                path: 'admin/users',
                name: 'AdminUsers',
                component: () => import('../views/AdminUsersView.vue'),
                meta: { perm: 'can_add_user' },
            },
            {
                path: 'forbidden',
                name: 'Forbidden',
                component: () => import('../views/ForbiddenView.vue'),
            }
        ],
        meta: { auth: true }
    },
    {
        path: '/:pathMatch(.*)*',
        name: 'NotFound',
        component: () => import('../views/NotFoundView.vue')
    }
];

const router = createRouter({
    history: createWebHistory(),
    routes,
});

router.beforeEach(async (to) => {
    const authStore = useAuthStore();
    const { auth, guest, perm } = to.meta;

    if (perm || (auth && !authStore.user)) {
        try {
            await authStore.fetchUser({ skipAuthRedirect: true });
        } catch (e) {
            console.error('Failed to fetch user context:', e);
            if (!authStore.isLoggedIn) return '/login';
            if (perm) return { name: 'Forbidden' };
        }
    }

    if (auth && !authStore.isLoggedIn) return '/login';
    if (perm && !authStore.can(perm)) return { name: 'Forbidden' };
    if (guest && authStore.isLoggedIn && to.name !== 'LoginCallback') return '/';
});

export default router;
