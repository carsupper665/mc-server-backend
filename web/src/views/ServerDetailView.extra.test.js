// @vitest-environment jsdom
import { shallowMount, flushPromises } from '@vue/test-utils';
import { createPinia, setActivePinia } from 'pinia';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { nextTick } from 'vue';
import { NButton, NSelect } from 'naive-ui';
import ServerDetailView from './ServerDetailView.vue';
import ModsView from './ModsView.vue';
import ModBrowser from '../components/ModBrowser.vue';
import ModCard from '../components/ModCard.vue';
import { useAuthStore } from '../store/auth';
import { useModInstallStore } from '../store/modInstall';
import api from '../api';
import { searchMods } from '../api/modrinth';

const messages = vi.hoisted(() => ({ success: vi.fn(), error: vi.fn(), info: vi.fn(), warning: vi.fn() }));
const push = vi.hoisted(() => vi.fn());
vi.mock('naive-ui', async () => ({ ...await vi.importActual('naive-ui'), useMessage: () => messages }));
vi.mock('vue-router', () => ({ useRouter: () => ({ push }), RouterLink: { name: 'RouterLink', props: ['to'], template: '<a><slot /></a>' } }));
vi.mock('../api', async () => ({ default: { get: vi.fn(), post: vi.fn(), delete: vi.fn() }, getSanitizedErrorMessage: (await vi.importActual('../utils/errorMapping')).extractAndSanitizeError }));
vi.mock('../components/ServerConsole.vue', () => ({ default: { template: '<div />' } }));
vi.mock('../components/MacroPanel.vue', () => ({ default: { template: '<div />' } }));
vi.mock('../api/modrinth', () => ({
    searchMods: vi.fn().mockResolvedValue({ hits: [], total_hits: 0 }),
    getGameVersions: vi.fn().mockResolvedValue([]),
    formatDownloads: String,
}));
vi.mock('../components/ModInstallModal.vue', () => ({ default: { name: 'ModInstallModal', props: ['show', 'mod', 'servers', 'presetServerId', 'installing'], template: '<div />' } }));

const GB = 1024 * 1024 * 1024;
let wrapper;
let pinia;

beforeEach(() => {
    vi.useFakeTimers();
    vi.clearAllMocks();
    vi.stubGlobal('fetch', vi.fn(() => new Promise(() => {})));
    pinia = createPinia();
    setActivePinia(pinia);
});
afterEach(() => { wrapper?.unmount(); vi.useRealTimers(); });

const mountDetail = async ({ detail, status = 'stopped', user = { role: 1, permissions: { server_max_mem: 3 * GB, max_mods_count: 50 } }, extra = {}, stubs = {} }) => {
    useAuthStore().user = user;
    api.get.mockImplementation(async url => {
        if (url.includes('/details/')) return { server: { server_id: 'test', display_name: 'My Server', ...detail } };
        for (const [key, value] of Object.entries(extra)) if (url.includes(key)) return value;
        if (url.includes('/status/')) return { status };
        return {};
    });
    wrapper = shallowMount(ServerDetailView, { props: { id: 'test' }, global: {
            plugins: [pinia],
            renderStubDefaultSlot: true,
            stubs: {
                Card: { props: ['title'], template: '<div><span>{{ title }}</span><slot name="header" /><slot name="header-extra" /><slot /></div>' },
                ModBrowser: false,
                ...stubs,
            },
        },
    });
    await flushPromises();
    return wrapper.vm.$.setupState;
};

it('shows the per-server memory limit, or unlimited for Root', async () => {
    let state = await mountDetail({ detail: { mod_loader: 'Vanilla' } });
    expect(state.memoryLimitText).toBe('3 GB');
    expect(wrapper.text()).toContain('單台上限 3 GB');
    wrapper.unmount();
    state = await mountDetail({ detail: { mod_loader: 'Vanilla' }, user: { role: 6, permissions: { unlimited: true } } });
    expect(wrapper.text()).toContain('單台上限 不限');
});

it('shows MC version for Vanilla and both versions for Fabric', async () => {
    let state = await mountDetail({ detail: { mod_loader: 'Vanilla', mc_version: '1.21.4', loader_version: '' } });
    expect(state.displayMcVersion).toBe('1.21.4');
    expect(state.displayLoaderVersion).toBe('');
    expect(wrapper.text()).toContain('MC VERSION');
    expect(wrapper.text()).not.toContain('LOADER VERSION');
    wrapper.unmount();
    state = await mountDetail({ detail: { mod_loader: 'Fabric', mc_version: '1.21.4', loader_version: '0.16.9' } });
    expect(wrapper.text()).toContain('1.21.4');
    expect(wrapper.text()).toContain('LOADER VERSION');
    expect(wrapper.text()).toContain('0.16.9');
});

it('shows the JVM card warning only when editing is permitted', async () => {
    await mountDetail({ detail: { mod_loader: 'Vanilla' }, user: { role: 6, permissions: { unlimited: true } } });
    expect(wrapper.text()).toContain('參數錯誤可能導致伺服器無法啟動');
    wrapper.unmount();
    await mountDetail({ detail: { mod_loader: 'Vanilla' } });
    expect(wrapper.text()).not.toContain('JVM ARGS');
    expect(wrapper.text()).not.toContain('參數錯誤可能導致伺服器無法啟動');
});

it('shows installed mods against the mod limit and the add button only for modded servers', async () => {
    const state = await mountDetail({
        detail: { mod_loader: 'Fabric' },
        extra: { '/mod/list/': [{ mod_id: 'a', name: 'A', enabled: true }, { mod_id: 'b', name: 'B', enabled: true }] },
    });
    state.handleTabChange('mods');
    await flushPromises();
    expect(wrapper.find('.mods-limit').text()).toBe('已安裝 2 / 50');
    expect(wrapper.find('.mods-count').text()).toBe('2 / 2');
    expect(wrapper.find('.add-mod-btn').exists()).toBe(true);
    wrapper.unmount();

    const root = await mountDetail({ detail: { mod_loader: 'Vanilla' }, user: { role: 6, permissions: { unlimited: true } } });
    root.handleTabChange('mods');
    await flushPromises();
    expect(wrapper.find('.mods-limit').text()).toBe('已安裝 0 / 不限');
    expect(wrapper.find('.add-mod-btn').exists()).toBe(false);
});

const loaderSelect = browser => browser.findAllComponents(NSelect).find(select => select.props('placeholder') === '載入器');

const openModBrowser = async detail => {
    await mountDetail({ detail });
    wrapper.get('.tab-switcher').findAllComponents(NButton).find(button => button.text() === 'MODS').vm.$emit('click');
    await nextTick();
    wrapper.getComponent('.add-mod-btn').vm.$emit('click');
    await nextTick();
    return wrapper.getComponent(ModBrowser);
};

it.each([
    ['Fabric', ['fabric']],
    ['Forge', ['forge']],
    ['NeoForge', ['neoforge']],
    ['Unknown', []],
    [undefined, []],
])('uses the server loader %s for the initial mod search when supported', async (loader, expectedLoaders) => {
    const browser = await openModBrowser({ mod_loader: loader, server_id: 'mcsfv-test', mc_version: '1.21.4' });

    expect(loaderSelect(browser).props('value')).toEqual(expectedLoaders);
    expect(searchMods).toHaveBeenNthCalledWith(1, expect.objectContaining({ loaders: expectedLoaders, versions: [] }));
});

it('allows changing, clearing and resetting the preset loader', async () => {
    const browser = await openModBrowser({ mod_loader: 'Fabric' });
    const select = loaderSelect(browser);

    select.vm.$emit('update:value', ['forge']);
    await flushPromises();
    expect(searchMods).toHaveBeenLastCalledWith(expect.objectContaining({ loaders: ['forge'] }));

    select.vm.$emit('update:value', []);
    await flushPromises();
    expect(searchMods).toHaveBeenLastCalledWith(expect.objectContaining({ loaders: [] }));

    select.vm.$emit('update:value', ['fabric']);
    await flushPromises();
    browser.findAllComponents(NButton).find(button => button.text() === '重置').vm.$emit('click');
    await nextTick();
    expect(select.props('value')).toEqual([]);
    expect(searchMods).toHaveBeenLastCalledWith(expect.objectContaining({ loaders: [] }));
});

it('leaves the initial loader filter empty on the standalone mods page', () => {
    api.get.mockResolvedValue([]);
    wrapper = shallowMount(ModsView, { global: {
        plugins: [pinia],
        renderStubDefaultSlot: true,
        stubs: { ModBrowser: false },
    } });

    expect(loaderSelect(wrapper.getComponent(ModBrowser)).props('value')).toEqual([]);
    expect(searchMods).toHaveBeenNthCalledWith(1, expect.objectContaining({ loaders: [] }));
});

it('installs a mod into this server through the shared queue and reloads the list', async () => {
    const state = await mountDetail({ detail: { mod_loader: 'Fabric', mc_version: '1.21.4' } });
    const modal = wrapper.findComponent({ name: 'ModInstallModal' });
    expect(modal.props('presetServerId')).toBe('test');
    expect(modal.props('servers')).toEqual([expect.objectContaining({ server_id: 'test' })]);
    api.post.mockResolvedValue({ job_id: 'job-1', status: 'queued' });
    await state.handleModInstall({ mod: { project_id: 'sodium', title: 'Sodium' }, server: state.serverDetails, versionId: '' });
    expect(api.post).toHaveBeenCalledWith('/api/v1/server/mod/add/test?async=true', { mod_id: 'sodium', version_id: '', auto_update: true }, { silent: true });
    const installs = useModInstallStore();
    expect(installs.jobs[0]).toMatchObject({ jobId: 'job-1', serverId: 'test', modTitle: 'Sodium' });
    api.get.mockClear();
    installs.updateJob('job-1', { status: 'completed' });
    await flushPromises();
    expect(api.get).toHaveBeenCalledWith('/api/v1/server/mod/list/test', { silent: true });
});

it('deletes the server only after typing its name and returns to the list', async () => {
    const state = await mountDetail({ detail: { mod_loader: 'Vanilla' } });
    state.openDeleteModal();
    expect(state.showDeleteModal).toBe(true);
    state.deleteConfirmText = 'wrong';
    await state.confirmDeleteServer();
    expect(api.delete).not.toHaveBeenCalled();
    state.deleteConfirmText = 'My Server';
    api.delete.mockResolvedValue({});
    await state.confirmDeleteServer();
    expect(api.delete).toHaveBeenCalledWith('/api/v1/server/del/test', { silent: true });
    expect(push).toHaveBeenCalledWith({ name: 'Servers' });
});

it('disables deletion while running or installing', async () => {
    let state = await mountDetail({ detail: { mod_loader: 'Vanilla' }, status: 'running' });
    expect(state.deleteDisabledReason).toBe('請先停止伺服器再刪除');
    expect(wrapper.find('.delete-server-btn').attributes('disabled')).toBeDefined();
    state.openDeleteModal();
    expect(state.showDeleteModal).toBe(false);
    wrapper.unmount();
    state = await mountDetail({ detail: { mod_loader: 'Vanilla', install_status: 'running', ins_ses_id: 'create-1' } });
    expect(state.deleteDisabledReason).toBe('安裝中無法刪除');
    state.deleteConfirmText = 'My Server';
    await state.confirmDeleteServer();
    expect(api.delete).not.toHaveBeenCalled();
});

it('shows a backend delete error through errorMapping', async () => {
    const state = await mountDetail({ detail: { mod_loader: 'Vanilla' } });
    state.openDeleteModal();
    state.deleteConfirmText = 'My Server';
    api.delete.mockRejectedValue({ response: { status: 409, data: { error: '請先停止伺服器', code: 'SERVER_RUNNING' } } });
    await state.confirmDeleteServer();
    expect(messages.error).toHaveBeenCalledWith('刪除失敗: 請先停止伺服器');
    expect(push).not.toHaveBeenCalled();
});

it('shows install progress, then allows starting once completed', async () => {
    const state = await mountDetail({ detail: { mod_loader: 'NeoForge', install_status: 'running', ins_ses_id: 'create-1' } });
    expect(state.isInstalling).toBe(true);
    expect(state.actionsDisabled).toBe(true);
    expect(wrapper.findComponent({ name: 'Alert' }).props('title')).toBe('安裝中');
    const installs = useModInstallStore();
    expect(installs.jobs.map(j => j.jobId)).toEqual(['create-1']);
    installs.updateJob('create-1', { percent: 40, message: 'running neoforge installer' });
    await flushPromises();
    expect(wrapper.text()).toContain('進度 40%');

    api.get.mockImplementation(async url => {
        if (url.includes('/status/')) return { status: 'stopped' };
        if (url.includes('/details/')) return { server: { server_id: 'test', display_name: 'My Server', install_status: 'completed', ins_ses_id: 'create-1' } };
        return {};
    });
    installs.updateJob('create-1', { status: 'completed' });
    await flushPromises();
    expect(state.isInstalling).toBe(false);
    expect(state.actionsDisabled).toBe(false);
});

it('shows the install error and a delete button when installation failed', async () => {
    const state = await mountDetail({
        detail: { mod_loader: 'Vanilla', install_status: 'failed', ins_ses_id: 'create-2' },
        extra: { '/mod/job/create-2': { status: 'failed', error: 'sha1 mismatch' } },
    });
    expect(state.installFailed).toBe(true);
    expect(state.actionsDisabled).toBe(true);
    expect(wrapper.findComponent({ name: 'Alert' }).props('title')).toBe('安裝失敗');
    expect(wrapper.text()).toContain('sha1 mismatch');
    expect(wrapper.find('.install-delete-btn').exists()).toBe(true);
    expect(state.deleteDisabledReason).toBe('');
});

it.each([
    ['Guest', { server_max_mem: GB, max_mods_count: 20 }, false, false],
    ['Member', { server_max_mem: 3 * GB, max_mods_count: 50 }, false, false],
    ['VIP', { server_max_mem: 8 * GB, max_mods_count: 256, can_back_up_server: true }, false, true],
    ['Root', { unlimited: true }, true, true],
    ['no permissions', undefined, false, false],
    ['zero quotas', { server_max_mem: 0, max_mods_count: 0 }, false, false],
])('shows server features according to the %s profile', async (role, permissions, editJvm, backup) => {
    await mountDetail({ detail: { mod_loader: 'Fabric' }, user: { permissions }, stubs: { ServerBackups: false } });
    const hasQuotas = role !== 'zero quotas' && role !== 'no permissions';
    expect(wrapper.text().includes('JVM ARGS')).toBe(editJvm);
    expect(wrapper.text().includes('儲存記憶體')).toBe(hasQuotas);
    expect(wrapper.text()).toContain('START');

    wrapper.get('.tab-switcher').findAllComponents(NButton).find(button => button.text() === 'MODS').vm.$emit('click');
    await flushPromises();
    expect(wrapper.find('.add-mod-btn').exists()).toBe(hasQuotas);

    wrapper.get('.tab-switcher').findAllComponents(NButton).find(button => button.text() === 'BACKUPS').vm.$emit('click');
    await flushPromises();
    expect(wrapper.getComponent({ name: 'ServerBackups' }).text().includes('NEW')).toBe(backup);
});

it('disables adding mods when the loaded list is at the quota', async () => {
    await mountDetail({
        detail: { mod_loader: 'Fabric' },
        user: { permissions: { max_mods_count: 1 } },
        extra: { '/mod/list/': [{ mod_id: 'a' }] },
    });
    const modal = wrapper.getComponent({ name: 'ModInstallModal' });
    wrapper.get('.tab-switcher').findAllComponents(NButton).find(button => button.text() === 'MODS').vm.$emit('click');
    await flushPromises();
    expect(wrapper.getComponent('.add-mod-btn').props('disabled')).toBe(true);
    expect(wrapper.text()).toContain('已達模組數量上限');
    expect(wrapper.getComponent({ name: 'ModInstallModal' }).vm).toBe(modal.vm);
});

it.each([undefined, 0, 10])('shows the standalone mod install action with a quota of %s', async limit => {
    useAuthStore().user = { permissions: { max_mods_count: limit } };
    searchMods.mockResolvedValueOnce({ hits: [{ project_id: 'test', title: 'Test Mod' }], total_hits: 1 });
    wrapper = shallowMount(ModsView, { global: {
        plugins: [pinia],
        renderStubDefaultSlot: true,
        stubs: { ModBrowser: false, ModCard: false },
    } });
    await flushPromises();
    expect(wrapper.getComponent(ModCard).text()).toContain('Test Mod');
    expect(wrapper.find('button[aria-label="Add mod"]').exists()).toBe(limit === 10);
    expect(wrapper.findComponent({ name: 'ModInstallModal' }).exists()).toBe(limit === 10);
});
