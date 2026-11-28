import { defineStore } from 'pinia';
import api from '../api';
import { roleName, UNLIMITED_LABEL } from '../utils/roles';
import {
    buildUserFromToken,
    clearAuthSession,
    getAccessToken,
    getTokenPayload,
    isTokenExpired,
    setAccessToken,
    setStoredUsername,
} from '../utils/authStorage';

const emailPattern = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;
const isEmail = (value) => emailPattern.test(String(value || '').trim());

const parseCallbackPayload = (query = {}) => {
    let code = String(query.code || '').trim();
    let id = String(query.id || '').trim();

    // Backward-compatible parser for malformed redirect:
    // /login/callback?code=<authCode>?=id<id>
    if (!id && code) {
        const markers = ['?=id', '?id=', '&id='];
        for (const marker of markers) {
            const idx = code.indexOf(marker);
            if (idx !== -1) {
                id = code.slice(idx + marker.length).trim();
                code = code.slice(0, idx).trim();
                break;
            }
        }
    }

    return { code, id };
};

/**
 * 認證 Store
 * 
 * @security 安全性注意事項：
 * - Access token 由前端保存並透過 Authorization: Bearer 傳送
 * - 所有受保護 API 一律附帶 X-Device-ID 與 C-MPMC-WEB-Header
 * - 登入後以 JWT payload 重建 user context，避免再依賴 cookie session
 */

export const useAuthStore = defineStore('auth', {
    state: () => ({
        user: null,
        loading: false,
    }),
    getters: {
        isLoggedIn: (state) => !!state.user,
        displayName: (state) => state.user?.display_name?.trim() || state.user?.username || '',
        roleName: (state) => roleName(state.user?.role),
        serverLimit: (state) => state.user?.permissions?.unlimited ? UNLIMITED_LABEL : state.user?.permissions?.max_server_count ?? '—',
        onlineLimit: (state) => state.user?.permissions?.unlimited ? UNLIMITED_LABEL : state.user?.permissions?.max_online_count ?? '—',
        can: (state) => (permission) => {
            const permissions = state.user?.permissions;
            const value = permissions?.[permission];
            return permissions?.unlimited === true || value === true || (typeof value === 'number' && value > 0);
        },
        canCreateServer() {
            return (count) => this.can('can_create_server') &&
                (this.can('unlimited') || count < this.user.permissions.max_server_count);
        },
    },
    actions: {
        clearAuthState() {
            this.user = null;
            clearAuthSession();
        },
        async login(username, password) {
            this.loading = true;
            try {
                const payload = isEmail(username)
                    ? { email: username, password }
                    : { username, password };
                const res = await api.withMeta.post('/Authentication/login', payload, { silent: true,
                    skipAuthToken: true
                });

                if (res.status === 202) {
                    setStoredUsername(username);
                    return {
                        status: res.status,
                        data: res.data,
                        requiresVerification: true
                    };
                }

                if (res.status < 200 || res.status >= 300) {
                    throw new Error(`Unexpected login status: ${res.status}`);
                }

                const token = res.data?.token;
                if (!token) {
                    throw new Error('伺服器沒有回傳 access token');
                }

                setStoredUsername(username);
                setAccessToken(token);
                await this.fetchUser();
                return {
                    status: res.status,
                    data: res.data,
                    requiresVerification: false
                };
            } finally {
                this.loading = false;
            }
        },
        async exchangeCallbackToken(query) {
            this.loading = true;
            try {
                if (query.state || query.error) {
                    if (query.error) throw new Error('FGF 登入未完成，請重新登入');
                    const res = await api.withMeta.post('/Authentication/fgf/callback', {
                        code: String(query.code || ''), state: String(query.state || '')
                    }, { silent: true, skipAuthToken: true, skipAuthRedirect: true });
                    if (!res.data?.token) throw new Error('FGF 登入失敗');
                    setAccessToken(res.data.token);
                    await this.fetchUser();
                    return res;
                }
                const { code, id } = parseCallbackPayload(query);
                if (!code || !id) {
                    throw new Error('登入連結無效或已損壞');
                }

                const res = await api.withMeta.get('/Authentication/challenge', {
                    params: { code, id },
                    skipAuthRedirect: true,
                    silent: true,
                    skipAuthToken: true
                });
                if (res.status < 200 || res.status >= 300) {
                    throw new Error(`Unexpected callback status: ${res.status}`);
                }

                const token = res.data?.token;
                if (!token) {
                    throw new Error('伺服器沒有回傳 access token');
                }

                setAccessToken(token);
                await this.fetchUser();
                return {
                    status: res.status,
                    data: res.data
                };
            } finally {
                this.loading = false;
            }
        },
        async logout() {
            try {
                await api.post('/logout', null, {
                    skipAuthRedirect: true,
                    silent: true
                });
            } finally {
                this.clearAuthState();
                window.location.href = '/login';
            }
        },
        async fetchUser(options = {}) {
            const token = getAccessToken();
            const payload = getTokenPayload(token);

            if (!token || !payload || isTokenExpired(payload)) {
                this.clearAuthState();
                throw new Error('Access token missing or expired');
            }

            try {
                const user = buildUserFromToken(token);
                if (!user) {
                    throw new Error('Invalid access token payload');
                }

                const profile = await api.get('/user/me', {
                    silent: true,
                    skipAuthRedirect: options.skipAuthRedirect === true
                });
                user.username = profile.username;
                user.display_name = String(profile.display_name || '').trim();
                user.role = profile.role;
                user.permissions = profile.permissions;
                this.user = user;
                return user;
            } catch (err) {
                const fallback = buildUserFromToken(token);
                if (err.response?.status === 401 || !fallback || isTokenExpired(payload)) {
                    this.clearAuthState();
                    throw err;
                }
                if (this.user) throw err;
                this.user = fallback;
                return fallback;
            }
        }
    }
});
