import AsyncStorage from '@react-native-async-storage/async-storage';
import { waitFor } from '@testing-library/react-native';
import { api, apiAvailable } from '../src/services/api';
import { getAccessToken } from '../src/services/secureStorage';
import { DEFAULT_SETTINGS } from '../src/services/localStore';
import { loadCachedSettings, loadCachedSettingsState, reconcileSettings, reconcileSettingsState, savePendingSettings } from '../src/services/settingsSync';
import { clearAccountSettings } from '../src/services/accountSettingsStorage';

jest.mock('@react-native-async-storage/async-storage', () => {
  const data = new Map();
  return { __esModule: true, default: {
    data,
    getItem: jest.fn(async (key) => data.get(key) ?? null),
    setItem: jest.fn(async (key, value) => { data.set(key, value); }),
    removeItem: jest.fn(async (key) => { data.delete(key); }),
  } };
});
jest.mock('../src/services/api', () => ({ apiAvailable: jest.fn(), tokenUserId: (token) => { try { return JSON.parse(atob(token.split('.')[1])).user_id; } catch { return null; } }, api: { preferences: jest.fn(), updatePreferences: jest.fn() } }));
jest.mock('../src/services/secureStorage', () => ({ getAccessToken: jest.fn() }));

const first = '11111111-1111-4111-8111-111111111111';
const second = '22222222-2222-4222-8222-222222222222';
const tokenFor = (id) => `head.${btoa(JSON.stringify({ user_id: id }))}.signature`;
const remote = { notifications_enabled: true, notification_radius_meters: 1000, ask_about_enforcement_after_parking: false, announce_open_spot_after_unparking: false };

beforeEach(() => {
  AsyncStorage.data.clear();
  jest.clearAllMocks();
  apiAvailable.mockReturnValue(true);
  getAccessToken.mockResolvedValue(tokenFor(first));
  api.preferences.mockResolvedValue(remote);
  api.updatePreferences.mockResolvedValue({});
});

test('failed preference writes stay local and retry before any remote read', async () => {
  api.updatePreferences.mockRejectedValueOnce(new Error('offline'));
  await savePendingSettings({ notificationsEnabled: false });
  await waitFor(() => expect(api.updatePreferences).toHaveBeenCalledTimes(1));
  expect((await loadCachedSettings()).notificationsEnabled).toBe(false);
  await reconcileSettings();
  expect(api.updatePreferences).toHaveBeenLastCalledWith(expect.objectContaining({ notifications_enabled: false }), first);
  expect(api.preferences).not.toHaveBeenCalled();
  expect((await loadCachedSettings()).notificationsEnabled).toBe(false);
});

test('a delayed server read cannot overwrite a newer local change', async () => {
  let release;
  api.preferences.mockImplementationOnce(() => new Promise((resolve) => { release = resolve; }));
  const syncing = reconcileSettings();
  await waitFor(() => expect(release).toBeDefined());
  await savePendingSettings({ notificationsEnabled: false });
  release(remote);
  await syncing;
  expect((await loadCachedSettings()).notificationsEnabled).toBe(false);
  await reconcileSettings();
  expect(api.updatePreferences).toHaveBeenCalledWith(expect.objectContaining({ notifications_enabled: false }), first);
});

test('pending settings are isolated by account and are not sent for another account', async () => {
  api.updatePreferences.mockRejectedValue(new Error('offline'));
  await savePendingSettings({ notificationsEnabled: false });
  await waitFor(() => expect(api.updatePreferences).toHaveBeenCalled());
  getAccessToken.mockResolvedValue(tokenFor(second));
  expect((await loadCachedSettings()).notificationsEnabled).toBe(true);
  api.updatePreferences.mockClear();
  await reconcileSettings();
  expect(api.updatePreferences).not.toHaveBeenCalled();
  expect(api.preferences).toHaveBeenCalledWith(second);
  getAccessToken.mockResolvedValue(tokenFor(first));
  expect((await loadCachedSettings()).notificationsEnabled).toBe(false);
});

test('removing one deleted account’s cache preserves other accounts', async () => {
  const prefix = 'parkopticon.accountSettings.v1.';
  AsyncStorage.data.set(prefix + first, 'first');
  AsyncStorage.data.set(prefix + second, 'second');
  await clearAccountSettings(first);
  expect(AsyncStorage.data.has(prefix + first)).toBe(false);
  expect(AsyncStorage.data.get(prefix + second)).toBe('second');
});

test('edits made during a slow write are saved and sent in order', async () => {
  let release;
  api.updatePreferences.mockImplementationOnce(() => new Promise((resolve) => { release = resolve; }));
  await savePendingSettings({ notificationsEnabled: false });
  await waitFor(() => expect(release).toBeDefined());
  await savePendingSettings({ notificationRadiusMeters: 500 });
  release({});
  await waitFor(() => expect(api.updatePreferences).toHaveBeenCalledTimes(2));
  expect(api.updatePreferences).toHaveBeenLastCalledWith({ notification_radius_meters: 500 }, first);
  expect((await loadCachedSettings()).notificationRadiusMeters).toBe(500);
});

test('first offline edit patches only that field and preserves server preferences', async () => {
  const serverPreferences = { ...remote, notifications_enabled: false, announce_open_spot_after_unparking: true, notification_radius_meters: 500 };
  api.updatePreferences.mockRejectedValueOnce(new Error('offline'));
  await savePendingSettings({ notificationRadiusMeters: 500 });
  await waitFor(() => expect(api.updatePreferences).toHaveBeenCalledTimes(1));
  expect(api.updatePreferences).toHaveBeenCalledWith({ notification_radius_meters: 500 }, first);
  api.updatePreferences.mockResolvedValue(serverPreferences);
  const settings = await reconcileSettings();
  expect(api.updatePreferences).toHaveBeenLastCalledWith({ notification_radius_meters: 500 }, first);
  expect(settings).toMatchObject({ notificationsEnabled: false, announceOpenSpotAfterUnparking: true, notificationRadiusMeters: 500 });
});

test('a first edit while a remote read is in flight preserves other server fields', async () => {
  let release;
  const serverPreferences = { ...remote, notifications_enabled: false, announce_open_spot_after_unparking: true };
  api.preferences.mockImplementationOnce(() => new Promise((resolve) => { release = resolve; }));
  api.updatePreferences.mockResolvedValue({ ...serverPreferences, notification_radius_meters: 500 });
  const syncing = reconcileSettings();
  await waitFor(() => expect(release).toBeDefined());
  await savePendingSettings({ notificationRadiusMeters: 500 });
  release(serverPreferences);
  const settings = await syncing;
  expect(api.updatePreferences).toHaveBeenCalledWith({ notification_radius_meters: 500 }, first);
  expect(settings).toMatchObject({ notificationsEnabled: false, announceOpenSpotAfterUnparking: true, notificationRadiusMeters: 500 });
});

test('a newer edit to the same field survives an in-flight patch', async () => {
  let release;
  api.updatePreferences.mockImplementationOnce(() => new Promise((resolve) => { release = resolve; }));
  api.updatePreferences.mockResolvedValue({ ...remote, notification_radius_meters: 750 });
  await savePendingSettings({ notificationRadiusMeters: 500 });
  await waitFor(() => expect(release).toBeDefined());
  await savePendingSettings({ notificationRadiusMeters: 750 });
  release({ ...remote, notification_radius_meters: 500 });
  await waitFor(() => expect(api.updatePreferences).toHaveBeenCalledTimes(2));
  expect(api.updatePreferences).toHaveBeenLastCalledWith({ notification_radius_meters: 750 }, first);
  await waitFor(async () => expect((await loadCachedSettings()).notificationRadiusMeters).toBe(750));
});

test('legacy pending snapshots are not replayed without field history', async () => {
  const prefix = 'parkopticon.accountSettings.v1.';
  AsyncStorage.data.set(prefix + first, JSON.stringify({ settings: { ...DEFAULT_SETTINGS, notificationRadiusMeters: 500 }, pending: true, revision: 1 }));
  api.preferences.mockResolvedValue({ ...remote, notifications_enabled: false, notification_radius_meters: 750 });
  const settings = await reconcileSettings();
  expect(api.updatePreferences).not.toHaveBeenCalled();
  expect(settings).toMatchObject({ notificationsEnabled: false, notificationRadiusMeters: 750 });
});

test('an explicit edit of a legacy snapshot patches only the newly edited field', async () => {
  const prefix = 'parkopticon.accountSettings.v1.';
  AsyncStorage.data.set(prefix + first, JSON.stringify({ settings: { ...DEFAULT_SETTINGS, notificationRadiusMeters: 500 }, pending: true, revision: 1 }));
  api.updatePreferences.mockResolvedValue({ ...remote, notifications_enabled: false, notification_radius_meters: 500, announce_open_spot_after_unparking: true });
  await savePendingSettings({ notificationRadiusMeters: 500 });
  await waitFor(() => expect(api.updatePreferences).toHaveBeenCalledWith({ notification_radius_meters: 500 }, first));
  await waitFor(async () => expect((await loadCachedSettings()).notificationsEnabled).toBe(false));
});

test('guest partial edits preserve other locally saved settings', async () => {
  apiAvailable.mockReturnValue(false);
  await savePendingSettings({ notificationsEnabled: false });
  await savePendingSettings({ notificationRadiusMeters: 500 });
  expect(await loadCachedSettings()).toMatchObject({ notificationsEnabled: false, notificationRadiusMeters: 500 });
});

test('an unknown account cache stays unavailable offline, then becomes editable after a server read', async () => {
  api.preferences.mockRejectedValueOnce(new Error('offline'));
  expect((await loadCachedSettingsState()).available).toBe(false);
  expect((await reconcileSettingsState()).available).toBe(false);
  expect((await reconcileSettingsState()).available).toBe(true);
  api.preferences.mockRejectedValue(new Error('offline'));
  expect((await reconcileSettingsState()).available).toBe(true);
});

test('a legacy pending snapshot remains unavailable until a successful server read', async () => {
  const prefix = 'parkopticon.accountSettings.v1.';
  AsyncStorage.data.set(prefix + first, JSON.stringify({ settings: DEFAULT_SETTINGS, pending: true, revision: 1 }));
  api.preferences.mockRejectedValueOnce(new Error('offline'));
  expect((await reconcileSettingsState()).available).toBe(false);
  expect(api.updatePreferences).not.toHaveBeenCalled();
  expect((await reconcileSettingsState()).available).toBe(true);
});

test('a previously synced legacy snapshot remains available offline', async () => {
  const prefix = 'parkopticon.accountSettings.v1.';
  AsyncStorage.data.set(prefix + first, JSON.stringify({ settings: { ...DEFAULT_SETTINGS, notificationsEnabled: false }, pending: false, revision: 1 }));
  api.preferences.mockRejectedValueOnce(new Error('offline'));
  const cached = await reconcileSettingsState();
  expect(cached.available).toBe(true);
  expect(cached.settings.notificationsEnabled).toBe(false);
});
