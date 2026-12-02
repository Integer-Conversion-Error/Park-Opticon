import AsyncStorage from '@react-native-async-storage/async-storage';
import * as SecureStore from 'expo-secure-store';
import { getGuestMode, setGuestMode, clearGuestMode } from '../src/services/guestMode';
import {
  clearPrivateSession,
  clearTokens,
  clearTokensForSession,
  getAccessToken,
  getPrivateSession,
  getRefreshToken,
  getSessionGeneration,
  saveRefreshedTokens,
  savePrivateSession,
  saveTokens,
} from '../src/services/secureStorage';
import { emitSignedOut, subscribeAuthState } from '../src/services/authEvents';

jest.mock('@react-native-async-storage/async-storage', () => {
  const values = new Map();
  return { __esModule: true, default: {
    values,
    getItem: jest.fn(async (key) => values.get(key) ?? null),
    setItem: jest.fn(async (key, value) => { values.set(key, value); }),
    removeItem: jest.fn(async (key) => { values.delete(key); }),
  } };
});

jest.mock('expo-secure-store', () => {
  const values = new Map();
  return {
    AFTER_FIRST_UNLOCK: 'after-first-unlock',
    values,
    getItemAsync: jest.fn(async (key) => values.get(key) ?? null),
    setItemAsync: jest.fn(async (key, value) => { values.set(key, value); }),
    deleteItemAsync: jest.fn(async (key) => { values.delete(key); }),
  };
});

beforeEach(() => {
  AsyncStorage.values.clear();
  SecureStore.values.clear();
  jest.clearAllMocks();
});

test('guest preference persists and clears', async () => {
  expect(await getGuestMode()).toBe(false);
  await setGuestMode();
  expect(await getGuestMode()).toBe(true);
  await clearGuestMode();
  expect(await getGuestMode()).toBe(false);
});

test('tokens and private parking session are cleared together on sign-out', async () => {
  await saveTokens({ access_token: 'access', refresh_token: 'refresh' });
  await savePrivateSession({ id: 'session', latitude: 43.6 });
  expect(await getAccessToken()).toBe('access');
  expect(await getRefreshToken()).toBe('refresh');
  expect(await getPrivateSession()).toMatchObject({ id: 'session' });
  await clearTokens();
  expect(await getAccessToken()).toBeNull();
  expect(await getRefreshToken()).toBeNull();
  expect(await getPrivateSession()).toBeNull();
});

test('a refresh response cannot replace credentials while a new login is being saved', async () => {
  await saveTokens({ access_token: 'a-access', refresh_token: 'a-refresh' });
  const generation = getSessionGeneration();
  let release;
  let started;
  const readStarted = new Promise((resolve) => { started = resolve; });
  SecureStore.getItemAsync.mockImplementationOnce(async (key) => {
    started();
    await new Promise((resolve) => { release = resolve; });
    return SecureStore.values.get(key) ?? null;
  });
  const refresh = saveRefreshedTokens({ access_token: 'a-new', refresh_token: 'a-new-refresh' }, generation, 'a-refresh');
  await readStarted;
  const login = saveTokens({ access_token: 'b-access', refresh_token: 'b-refresh' });
  release();
  expect(await refresh).toBe(false);
  await login;
  expect(await getAccessToken()).toBe('b-access');
  expect(await getRefreshToken()).toBe('b-refresh');
});

test('a stale refresh rejection cannot clear a newer login', async () => {
  await saveTokens({ access_token: 'a-access', refresh_token: 'a-refresh' });
  const generation = getSessionGeneration();
  await saveTokens({ access_token: 'b-access', refresh_token: 'b-refresh' });
  expect(await clearTokensForSession(generation, 'a-refresh')).toBeNull();
  expect(await getAccessToken()).toBe('b-access');
  expect(await getRefreshToken()).toBe('b-refresh');
});

test('only the matching refresh token can rotate an active session', async () => {
  await saveTokens({ access_token: 'access', refresh_token: 'refresh' });
  const generation = getSessionGeneration();
  expect(await saveRefreshedTokens({ access_token: 'ignored', refresh_token: 'ignored' }, generation, 'wrong')).toBe(false);
  expect(await getAccessToken()).toBe('access');
  expect(await saveRefreshedTokens({ access_token: 'rotated', refresh_token: 'next' }, generation, 'refresh')).toBe(true);
  expect(await getAccessToken()).toBe('rotated');
  expect(await getRefreshToken()).toBe('next');
});

test('a refresh rejection clears credentials only if its refresh token is still current', async () => {
  await saveTokens({ access_token: 'access', refresh_token: 'refresh' });
  const generation = getSessionGeneration();
  expect(await clearTokensForSession(generation, 'older-token')).toBeNull();
  expect(await getAccessToken()).toBe('access');
  expect(await clearTokensForSession(generation, 'refresh')).toBe(generation + 1);
  expect(await getAccessToken()).toBeNull();
  expect(await getRefreshToken()).toBeNull();
});

test('corrupt private session is discarded and can be replaced', async () => {
  SecureStore.values.set('parkopticon.private.active_session', 'not-json');
  expect(await getPrivateSession()).toBeNull();
  expect(SecureStore.values.has('parkopticon.private.active_session')).toBe(false);
  await savePrivateSession({ id: 'new-session' });
  await clearPrivateSession();
  expect(await getPrivateSession()).toBeNull();
});

test('auth events notify active subscribers only', () => {
  const listener = jest.fn();
  const unsubscribe = subscribeAuthState(listener);
  emitSignedOut();
  expect(listener).toHaveBeenCalledWith(false);
  unsubscribe();
  emitSignedOut();
  expect(listener).toHaveBeenCalledTimes(1);
});
