// @vitest-environment jsdom
import { createPinia, setActivePinia } from 'pinia';
import { beforeEach, expect, it, vi } from 'vitest';
import api from '../api';
import { useAuthStore } from '../store/auth';
import { setAccessToken } from '../utils/authStorage';
import router from './index';

vi.mock('vue-router', async importOriginal => {
    const vueRouter = await importOriginal();
    return { ...vueRouter, createWebHistory: vueRouter.createMemoryHistory };
});
vi.mock('../api', () => ({ default: { get: vi.fn() }, getSanitizedErrorMessage: vi.fn() }));

const profile = { username: 'user', permissions: { unlimited: true } };

beforeEach(async () => {
    setActivePinia(createPinia());
    localStorage.clear();
    await router.replace('/login');
    vi.resetAllMocks();
    setAccessToken(`e30.${btoa(JSON.stringify({ username: 'user', exp: 4102444800 }))}.sig`);
});

it('fetches the profile once on initial entry to a protected page', async () => {
    api.get.mockResolvedValue(profile);
    await router.push('/admin/users');
    expect(router.currentRoute.value.name).toBe('AdminUsers');
    expect(api.get).toHaveBeenCalledExactlyOnceWith('/user/me', { silent: true, skipAuthRedirect: true });
    expect(useAuthStore().can('can_add_user')).toBe(true);
});

it('fetches once on first entry without permission and goes to the Forbidden page', async () => {
    api.get.mockResolvedValue({ username: 'user', permissions: { can_add_user: false } });
    await router.push('/admin/users');
    expect(router.currentRoute.value.name).toBe('Forbidden');
    expect(api.get).toHaveBeenCalledTimes(1);
});

it.each([
    ['role changed', { permissions: { can_add_user: false } }],
    ['missing permissions', {}],
])('blocks a cached Root session when the latest profile has %s', async (_, response) => {
    useAuthStore().user = profile;
    api.get.mockResolvedValue({ username: 'user', ...response });
    await router.push('/admin/users');
    expect(router.currentRoute.value.name).toBe('Forbidden');
    expect(api.get).toHaveBeenCalledTimes(1);
    expect(useAuthStore().can('can_add_user')).toBe(false);
});

it('blocks entry on a failed refresh and keeps the existing permissions for other pages', async () => {
    const auth = useAuthStore();
    auth.user = profile;
    api.get.mockRejectedValue({ response: { status: 503 } });
    await router.push('/admin/users');
    expect(router.currentRoute.value.name).toBe('Forbidden');
    expect(auth.user).toEqual(profile);
    expect(auth.can('can_add_user')).toBe(true);

    await router.push('/');
    expect(router.currentRoute.value.name).toBe('Dashboard');
    expect(api.get).toHaveBeenCalledTimes(1);
    expect(auth.can('can_add_user')).toBe(true);
});

it('refreshes permissions before entry and reuses them on ordinary pages', async () => {
    useAuthStore().user = { username: 'user', permissions: {} };
    api.get.mockResolvedValue(profile);
    await router.push('/admin/users');
    expect(router.currentRoute.value.name).toBe('AdminUsers');
    await router.push('/');
    expect(router.currentRoute.value.name).toBe('Dashboard');
    expect(api.get).toHaveBeenCalledTimes(1);
});

it('redirects to Login and clears the cached session on 401', async () => {
    useAuthStore().user = profile;
    await router.push('/');
    api.get.mockRejectedValue({ response: { status: 401 } });
    await router.push('/admin/users');
    expect(router.currentRoute.value.name).toBe('Login');
    expect(useAuthStore().user).toBeNull();
    expect(api.get).toHaveBeenCalledTimes(1);
});
