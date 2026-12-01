import AsyncStorage from '@react-native-async-storage/async-storage';
import { api, apiAvailable, tokenUserId } from './api';
import { getAccessToken } from './secureStorage';
import { DEFAULT_SETTINGS, loadSettings, saveSettings } from './localStore';
import { normalizeNotificationRadius } from './notificationSettings';
import { ACCOUNT_SETTINGS_PREFIX, withAccountSettingsLock as withAccountLock } from './accountSettingsStorage';

const syncs = new Map();

// The account ID is used only to partition local data. The server independently
// validates the token and authorizes each request.
export const getSettingsAccountId = async () => {
  if (!apiAvailable()) return null;
  const token = await getAccessToken();
  try {
    const id = tokenUserId(token);
    return typeof id === 'string' && /^[0-9a-f-]{36}$/i.test(id) ? id : null;
  } catch {
    return null;
  }
};

const normalize = (settings) => ({
  ...DEFAULT_SETTINGS,
  ...settings,
  notificationRadiusMeters: normalizeNotificationRadius(settings?.notificationRadiusMeters),
});
const fromRemote = (remote) => normalize({
  notificationsEnabled: remote.notifications_enabled,
  notificationRadiusMeters: remote.notification_radius_meters,
  askAboutEnforcementAfterParking: remote.ask_about_enforcement_after_parking,
  announceOpenSpotAfterUnparking: remote.announce_open_spot_after_unparking,
});
const toRemote = (settings) => ({
  notifications_enabled: settings.notificationsEnabled,
  notification_radius_meters: settings.notificationRadiusMeters,
  ask_about_enforcement_after_parking: settings.askAboutEnforcementAfterParking,
  announce_open_spot_after_unparking: settings.announceOpenSpotAfterUnparking,
});

const readRecord = async (accountId) => {
  const raw = await AsyncStorage.getItem(ACCOUNT_SETTINGS_PREFIX + accountId);
  try {
    const value = raw ? JSON.parse(raw) : null;
    return { settings: normalize(value?.settings), pending: value?.pending === true, revision: value?.revision || 0 };
  } catch {
    return { settings: normalize(), pending: false, revision: 0 };
  }
};
const writeRecord = (accountId, record) => AsyncStorage.setItem(ACCOUNT_SETTINGS_PREFIX + accountId, JSON.stringify(record));

// Guest preferences remain separate from every authenticated account.
export const loadCachedSettings = async () => {
  if (!apiAvailable()) return loadSettings();
  const accountId = await getSettingsAccountId();
  if (!accountId) return normalize();
  return withAccountLock(accountId, async () => (await readRecord(accountId)).settings);
};

export const savePendingSettings = async (settings) => {
  if (!apiAvailable()) return saveSettings(settings);
  const accountId = await getSettingsAccountId();
  if (!accountId) throw new Error('Unable to identify account for settings');
  const result = await withAccountLock(accountId, async () => {
    if (await getSettingsAccountId() !== accountId) throw new Error('The signed-in account changed.');
    const record = await readRecord(accountId);
    const next = { settings: normalize(settings), pending: true, revision: record.revision + 1 };
    await writeRecord(accountId, next);
    return next.settings;
  });
  // Persist before the network attempt, so interrupted writes are retried later.
  syncAccountSettings(accountId).catch(() => {});
  return result;
};

const syncAccountSettings = (accountId) => {
  if (syncs.has(accountId)) return syncs.get(accountId);
  const task = (async () => {
    while (await getSettingsAccountId() === accountId) {
      const record = await withAccountLock(accountId, () => readRecord(accountId));
      if (record.pending) {
        await api.updatePreferences(toRemote(record.settings), accountId);
        const remaining = await withAccountLock(accountId, async () => {
          if (await getSettingsAccountId() !== accountId) return false;
          const current = await readRecord(accountId);
          if (current.revision === record.revision) {
            await writeRecord(accountId, { ...current, pending: false });
            return false;
          }
          return true;
        });
        if (remaining) continue;
        return record.settings;
      }
      const remote = await api.preferences(accountId);
      const result = await withAccountLock(accountId, async () => {
        if (await getSettingsAccountId() !== accountId) return { settings: normalize(), pending: false };
        const current = await readRecord(accountId);
        if (current.pending || current.revision !== record.revision) return { settings: current.settings, pending: current.pending };
        const next = { ...current, settings: fromRemote(remote) };
        await writeRecord(accountId, next);
        return { settings: next.settings, pending: false };
      });
      if (result.pending) continue;
      return result.settings;
    }
    return null;
  })();
  syncs.set(accountId, task);
  task.finally(() => { if (syncs.get(accountId) === task) syncs.delete(accountId); }).catch(() => {});
  return task;
};

export const reconcileSettings = async () => {
  if (!apiAvailable()) return loadSettings();
  const accountId = await getSettingsAccountId();
  if (!accountId) return normalize();
  try {
    await syncAccountSettings(accountId);
  } catch {
    // Keep the last saved values and leave pending changes for the next retry.
  }
  if (await getSettingsAccountId() !== accountId) return normalize();
  return withAccountLock(accountId, async () => (await readRecord(accountId)).settings);
};
