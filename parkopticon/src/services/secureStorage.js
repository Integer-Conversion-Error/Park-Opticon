import { Platform } from 'react-native';
import * as SecureStore from 'expo-secure-store';

const ACCESS_TOKEN_KEY = 'parkopticon.auth.access_token';
const REFRESH_TOKEN_KEY = 'parkopticon.auth.refresh_token';
const PRIVATE_SESSION_KEY = 'parkopticon.private.active_session';

const secureOptions = {
  keychainAccessible: SecureStore.AFTER_FIRST_UNLOCK,
};

const canPersistSecurely = Platform.OS !== 'web';
let sessionGeneration = 0;
let tokenOperation = Promise.resolve();

// Serialize credential reads and writes: access and refresh tokens are a pair,
// and an old network response must not replace a newer signed-in session.
const withTokenLock = (operation) => {
  const next = tokenOperation.catch(() => {}).then(operation);
  tokenOperation = next;
  return next;
};

export const getSessionGeneration = () => sessionGeneration;

export const getAccessToken = () => withTokenLock(() => (canPersistSecurely ? SecureStore.getItemAsync(ACCESS_TOKEN_KEY) : null));

export const getRefreshToken = () => withTokenLock(() => (canPersistSecurely ? SecureStore.getItemAsync(REFRESH_TOKEN_KEY) : null));

const writeTokens = async ({ access_token: accessToken, refresh_token: refreshToken }) => {
  if (!canPersistSecurely) return;
  if (accessToken) await SecureStore.setItemAsync(ACCESS_TOKEN_KEY, accessToken, secureOptions);
  if (refreshToken) await SecureStore.setItemAsync(REFRESH_TOKEN_KEY, refreshToken, secureOptions);
};

const deleteTokens = async () => {
  if (!canPersistSecurely) return;
  await Promise.all([
    SecureStore.deleteItemAsync(ACCESS_TOKEN_KEY),
    SecureStore.deleteItemAsync(REFRESH_TOKEN_KEY),
    SecureStore.deleteItemAsync(PRIVATE_SESSION_KEY),
  ]);
};

export const saveTokens = (tokens) => {
  sessionGeneration += 1;
  return withTokenLock(() => writeTokens(tokens));
};

export const clearTokens = () => {
  sessionGeneration += 1;
  return withTokenLock(deleteTokens);
};

export const saveRefreshedTokens = (tokens, expectedGeneration, expectedRefreshToken) => withTokenLock(async () => {
  if (sessionGeneration !== expectedGeneration || !canPersistSecurely) return false;
  const currentRefreshToken = await SecureStore.getItemAsync(REFRESH_TOKEN_KEY);
  if (sessionGeneration !== expectedGeneration || currentRefreshToken !== expectedRefreshToken) return false;
  await writeTokens(tokens);
  return sessionGeneration === expectedGeneration;
});

// Returns the generation of the cleared session, or null if a newer login won.
export const clearTokensForSession = (expectedGeneration, expectedRefreshToken) => withTokenLock(async () => {
  if (sessionGeneration !== expectedGeneration) return null;
  const currentRefreshToken = canPersistSecurely ? await SecureStore.getItemAsync(REFRESH_TOKEN_KEY) : null;
  if (sessionGeneration !== expectedGeneration || (expectedRefreshToken !== undefined && currentRefreshToken !== expectedRefreshToken)) return null;
  sessionGeneration += 1;
  const clearedGeneration = sessionGeneration;
  await deleteTokens();
  return clearedGeneration;
});

export const getPrivateSession = async () => {
  if (!canPersistSecurely) return null;
  const raw = await SecureStore.getItemAsync(PRIVATE_SESSION_KEY);
  if (!raw) return null;
  try {
    return JSON.parse(raw);
  } catch {
    await SecureStore.deleteItemAsync(PRIVATE_SESSION_KEY);
    return null;
  }
};

export const savePrivateSession = async (session) => {
  if (!canPersistSecurely) return session;
  await SecureStore.setItemAsync(PRIVATE_SESSION_KEY, JSON.stringify(session), secureOptions);
  return session;
};

export const clearPrivateSession = () => SecureStore.deleteItemAsync(PRIVATE_SESSION_KEY);
