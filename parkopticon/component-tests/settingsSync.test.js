import AsyncStorage from '@react-native-async-storage/async-storage';
import { waitFor } from '@testing-library/react-native';
import { api, apiAvailable } from '../src/services/api';
import { getAccessToken } from '../src/services/secureStorage';
import { DEFAULT_SETTINGS } from '../src/services/localStore';
import { loadCachedSettings, reconcileSettings, savePendingSettings } from '../src/services/settingsSync';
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
  await savePendingSettings({ ...DEFAULT_SETTINGS, notificationsEnabled: false });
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
  await savePendingSettings({ ...DEFAULT_SETTINGS, notificationsEnabled: false });
  release(remote);
  await syncing;
  expect((await loadCachedSettings()).notificationsEnabled).toBe(false);
  await reconcileSettings();
  expect(api.updatePreferences).toHaveBeenCalledWith(expect.objectContaining({ notifications_enabled: false }), first);
});

test('pending settings are isolated by account and are not sent for another account', async () => {
  api.updatePreferences.mockRejectedValue(new Error('offline'));
  await savePendingSettings({ ...DEFAULT_SETTINGS, notificationsEnabled: false });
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
  await savePendingSettings({ ...DEFAULT_SETTINGS, notificationsEnabled: false });
  await waitFor(() => expect(release).toBeDefined());
  await savePendingSettings({ ...DEFAULT_SETTINGS, notificationsEnabled: false, notificationRadiusMeters: 500 });
  release({});
  await waitFor(() => expect(api.updatePreferences).toHaveBeenCalledTimes(2));
  expect(api.updatePreferences).toHaveBeenLastCalledWith(expect.objectContaining({ notifications_enabled: false, notification_radius_meters: 500 }), first);
  expect((await loadCachedSettings()).notificationRadiusMeters).toBe(500);
});
