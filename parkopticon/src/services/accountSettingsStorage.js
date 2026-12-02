import AsyncStorage from '@react-native-async-storage/async-storage';

export const ACCOUNT_SETTINGS_PREFIX = 'parkopticon.accountSettings.v1.';
const locks = new Map();
export const withAccountSettingsLock = (accountId, work) => {
  const previous = locks.get(accountId) || Promise.resolve();
  const current = previous.catch(() => {}).then(work);
  locks.set(accountId, current);
  current.finally(() => { if (locks.get(accountId) === current) locks.delete(accountId); }).catch(() => {});
  return current;
};
export const clearAccountSettings = (accountId) => withAccountSettingsLock(accountId, () => AsyncStorage.removeItem(ACCOUNT_SETTINGS_PREFIX + accountId));
