import AsyncStorage from '@react-native-async-storage/async-storage';
import { api, apiAvailable, tokenUserId } from './api';
import { getAccessToken } from './secureStorage';
import { DEFAULT_SETTINGS, loadSettings, saveSettings } from './localStore';
import { normalizeNotificationRadius } from './notificationSettings';
import { ACCOUNT_SETTINGS_PREFIX, withAccountSettingsLock as withAccountLock } from './accountSettingsStorage';

const syncs = new Map();
const fields = {
  notificationsEnabled: 'notifications_enabled',
  notificationRadiusMeters: 'notification_radius_meters',
  askAboutEnforcementAfterParking: 'ask_about_enforcement_after_parking',
  announceOpenSpotAfterUnparking: 'announce_open_spot_after_unparking',
};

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

// The server returns the complete current preferences after both GET and PATCH.
// Keep local pending edits over that response; unrelated fields remain server-owned.
const mergeRemote = (settings, remote, dirty) => {
  const merged = { ...settings };
  for (const [field, remoteField] of Object.entries(fields)) {
    if (dirty[field]) continue;
    const value = remote?.[remoteField];
    if (field === 'notificationRadiusMeters') {
      if (Number.isFinite(value)) merged[field] = normalizeNotificationRadius(value);
    } else if (typeof value === 'boolean') {
      merged[field] = value;
    }
  }
  return normalize(merged);
};

const isCompleteRemote = (remote) => Object.entries(fields).every(([field, remoteField]) => (
  field === 'notificationRadiusMeters'
    ? Number.isFinite(remote?.[remoteField])
    : typeof remote?.[remoteField] === 'boolean'
));

const toRemote = (settings, dirty) => Object.fromEntries(
  Object.entries(fields)
    .filter(([field]) => dirty[field])
    .map(([field, remoteField]) => [remoteField, settings[field]])
);

const readRecord = async (accountId) => {
  const raw = await AsyncStorage.getItem(ACCOUNT_SETTINGS_PREFIX + accountId);
  try {
    const value = raw ? JSON.parse(raw) : null;
    const revision = Number.isSafeInteger(value?.revision) && value.revision >= 0 ? value.revision : 0;
    // Legacy pending snapshots have no field history. Keep them as an offline
    // cache, but never replay their unknown values over server preferences.
    const dirty = {};
    for (const field of Object.keys(fields)) {
      if (Number.isSafeInteger(value?.dirty?.[field]) && value.dirty[field] > 0) {
        dirty[field] = value.dirty[field];
      }
    }
    const initialized = value?.initialized === true ||
      (value?.initialized === undefined && value?.pending === false);
    return { settings: normalize(value?.settings), dirty, revision, initialized };
  } catch {
    return { settings: normalize(), dirty: {}, revision: 0, initialized: false };
  }
};
const writeRecord = (accountId, record) => AsyncStorage.setItem(ACCOUNT_SETTINGS_PREFIX + accountId, JSON.stringify(record));
const hasDirtyFields = (record) => Object.keys(record.dirty).length > 0;

// Guest preferences remain separate from every authenticated account.
export const loadCachedSettingsState = async () => {
  if (!apiAvailable()) return { settings: await loadSettings(), available: true };
  const accountId = await getSettingsAccountId();
  if (!accountId) return { settings: normalize(), available: false };
  return withAccountLock(accountId, async () => {
    const record = await readRecord(accountId);
    return { settings: record.settings, available: record.initialized };
  });
};

export const loadCachedSettings = async () => (await loadCachedSettingsState()).settings;

// Callers pass only fields the user actually edited, never the displayed defaults.
export const savePendingSettings = async (changes) => {
  const updates = {};
  for (const field of Object.keys(fields)) {
    if (!Object.prototype.hasOwnProperty.call(changes, field)) continue;
    if (field === 'notificationRadiusMeters' && Number.isFinite(changes[field])) {
      updates[field] = normalizeNotificationRadius(changes[field]);
    } else if (field !== 'notificationRadiusMeters' && typeof changes[field] === 'boolean') {
      updates[field] = changes[field];
    }
  }
  if (Object.keys(updates).length === 0) throw new Error('No valid settings to save');
  if (!apiAvailable()) {
    return withAccountLock('guest', async () => saveSettings({ ...(await loadSettings()), ...updates }));
  }
  const accountId = await getSettingsAccountId();
  if (!accountId) throw new Error('Unable to identify account for settings');
  const result = await withAccountLock(accountId, async () => {
    if (await getSettingsAccountId() !== accountId) throw new Error('The signed-in account changed.');
    const record = await readRecord(accountId);
    const revision = record.revision + 1;
    const dirty = { ...record.dirty };
    for (const field of Object.keys(updates)) dirty[field] = revision;
    const next = { ...record, settings: normalize({ ...record.settings, ...updates }), dirty, revision };
    await writeRecord(accountId, next);
    return next.settings;
  });
  // Persist before the network attempt, so interrupted writes are retried later.
  scheduleSync(accountId);
  return result;
};

const syncAccountSettings = (accountId) => {
  if (syncs.has(accountId)) return syncs.get(accountId);
  const task = (async () => {
    while (await getSettingsAccountId() === accountId) {
      const record = await withAccountLock(accountId, () => readRecord(accountId));
      const pending = hasDirtyFields(record);
      const remote = pending
        ? await api.updatePreferences(toRemote(record.settings, record.dirty), accountId)
        : await api.preferences(accountId);
      const result = await withAccountLock(accountId, async () => {
        if (await getSettingsAccountId() !== accountId) return null;
        const current = await readRecord(accountId);
        const dirty = { ...current.dirty };
        if (pending) {
          for (const [field, sentRevision] of Object.entries(record.dirty)) {
            if (dirty[field] === sentRevision) delete dirty[field];
          }
        }
        const next = { ...current, dirty, initialized: current.initialized || isCompleteRemote(remote), settings: mergeRemote(current.settings, remote, dirty) };
        await writeRecord(accountId, next);
        return next;
      });
      if (!result) return null;
      if (hasDirtyFields(result)) continue;
      return result.settings;
    }
    return null;
  })();
  syncs.set(accountId, task);
  task.finally(() => { if (syncs.get(accountId) === task) syncs.delete(accountId); }).catch(() => {});
  return task;
};

// A new edit can land just after an in-flight sync reads the last pending
// record. Recheck after a successful sync so that edit is not stranded; failed
// requests wait for the next foreground/focus/timer retry instead of spinning.
const scheduleSync = (accountId) => {
  syncAccountSettings(accountId).then(async () => {
    if (await getSettingsAccountId() !== accountId) return;
    const pending = await withAccountLock(accountId, async () => hasDirtyFields(await readRecord(accountId)));
    if (pending) scheduleSync(accountId);
  }).catch(() => {});
};

export const reconcileSettingsState = async () => {
  if (!apiAvailable()) return { settings: await loadSettings(), available: true };
  const accountId = await getSettingsAccountId();
  if (!accountId) return { settings: normalize(), available: false };
  try {
    await syncAccountSettings(accountId);
  } catch {
    // Keep the last saved values and leave pending changes for the next retry.
  }
  if (await getSettingsAccountId() !== accountId) return { settings: normalize(), available: false };
  return withAccountLock(accountId, async () => {
    const record = await readRecord(accountId);
    return { settings: record.settings, available: record.initialized };
  });
};

export const reconcileSettings = async () => (await reconcileSettingsState()).settings;
