import {
  clearTokensForSession,
  getAccessToken,
  getRefreshToken,
  getSessionGeneration,
  saveRefreshedTokens,
  saveTokens,
} from './secureStorage';
import { emitSignedOut } from './authEvents';
import { clearAccountSettings } from './accountSettingsStorage';

const configuredBaseURL = process.env.EXPO_PUBLIC_API_URL;
const API_BASE_URL = configuredBaseURL ? configuredBaseURL.replace(/\/$/, '') : '';
const refreshPromises = new Map();
let guestMode = false;

export class ApiError extends Error {
  constructor(message, status, code) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
  }
}

export const apiConfigured = Boolean(API_BASE_URL);
export const apiAvailable = () => apiConfigured && !guestMode;
export const setApiGuestMode = (enabled) => { guestMode = Boolean(enabled); };

const parseError = async (response) => {
  let payload = null;
  try {
    payload = await response.json();
  } catch {
    // Keep the response generic when the server did not return JSON.
  }
  const nested = payload?.error;
  const message = typeof nested === 'object' ? nested.message : nested;
  const code = typeof nested === 'object' ? nested.code : undefined;
  return new ApiError(message || `Request failed (${response.status})`, response.status, code);
};

export const tokenUserId = (token) => {
  try {
    const encoded = token.split('.')[1].replace(/-/g, '+').replace(/_/g, '/');
    const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/';
    let bits = 0; let value = 0; let decoded = '';
    for (const character of encoded) {
      const digit = alphabet.indexOf(character);
      if (digit < 0) break;
      value = (value << 6) | digit; bits += 6;
      if (bits >= 8) { bits -= 8; decoded += String.fromCharCode((value >> bits) & 255); }
    }
    return JSON.parse(decoded).user_id;
  } catch { return null; }
};

const accountChanged = () => new ApiError('The signed-in account changed.', 0, 'account_changed');

const request = async (path, options = {}, allowRefresh = true, expectedUserId = null, expectedGeneration = null) => {
  if (!apiConfigured) {
    throw new ApiError('This build has no backend address. Configure EXPO_PUBLIC_API_URL and rebuild to complete sign-in.', 0, 'api_not_configured');
  }
  if (!apiAvailable()) throw new ApiError('Account sync is unavailable in guest mode.', 0, 'guest_mode');

  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), 12000);
  const headers = { Accept: 'application/json', ...(options.body ? { 'Content-Type': 'application/json' } : {}), ...(options.headers || {}) };
  const generation = expectedGeneration ?? getSessionGeneration();

  try {
    const accessToken = await getAccessToken();
    if (generation !== getSessionGeneration() || (expectedUserId && (!accessToken || tokenUserId(accessToken) !== expectedUserId))) throw accountChanged();
    if (accessToken) headers.Authorization = `Bearer ${accessToken}`;
    const response = await fetch(`${API_BASE_URL}${path}`, {
      ...options,
      headers,
      signal: controller.signal,
    });
    if (generation !== getSessionGeneration()) throw accountChanged();
    if (response.status === 401 && allowRefresh && !path.includes('/auth/refresh')) {
      await refreshAccessToken(generation, accessToken);
      return request(path, options, false, expectedUserId, generation);
    }
    if (!response.ok) throw await parseError(response);
    if (response.status === 204) return null;
    const payload = await response.json();
    if (generation !== getSessionGeneration()) throw accountChanged();
    return payload;
  } catch (error) {
    if (error?.name === 'AbortError') throw new ApiError('The request timed out. Check your connection and try again.', 0, 'timeout');
    throw error;
  } finally {
    clearTimeout(timer);
  }
};

const refreshAccessToken = async (generation, failedAccessToken) => {
  if (generation !== getSessionGeneration()) throw accountChanged();
  if (!refreshPromises.has(generation)) {
    const pending = (async () => {
      const currentAccessToken = await getAccessToken();
      if (generation !== getSessionGeneration()) throw accountChanged();
      // Another request may already have rotated this session's tokens.
      if (currentAccessToken !== failedAccessToken) return;
      const refreshToken = await getRefreshToken();
      if (generation !== getSessionGeneration()) throw accountChanged();
      try {
        if (!refreshToken) throw new ApiError('Your session has expired.', 401, 'session_expired');
        const response = await request('/api/v1/auth/refresh', {
          method: 'POST',
          body: JSON.stringify({ refresh_token: refreshToken }),
        }, false, null, generation);
        if (!await saveRefreshedTokens(response, generation, refreshToken)) throw accountChanged();
        return response;
      } catch (error) {
        if (generation !== getSessionGeneration()) throw accountChanged();
        if (error?.status === 401 || error?.status === 403) {
          const clearedGeneration = await clearTokensForSession(generation, refreshToken);
          if (clearedGeneration !== null && clearedGeneration === getSessionGeneration()) emitSignedOut();
          else throw accountChanged();
        }
        throw error;
      }
    })();
    refreshPromises.set(generation, pending);
    pending.finally(() => { if (refreshPromises.get(generation) === pending) refreshPromises.delete(generation); }).catch(() => {});
  }
  return refreshPromises.get(generation);
};

export const api = {
  requestPasswordReset: (email) => request('/api/v1/auth/password-reset/request', { method: 'POST', body: JSON.stringify({ email }) }, false),
  confirmPasswordReset: (payload) => request('/api/v1/auth/password-reset/confirm', { method: 'POST', body: JSON.stringify(payload) }, false),
  register: async (payload) => {
    const response = await request('/api/v1/auth/register', { method: 'POST', body: JSON.stringify(payload) }, false);
    await saveTokens(response);
    return response;
  },
  login: async (payload) => {
    const response = await request('/api/v1/auth/login', { method: 'POST', body: JSON.stringify(payload) }, false);
    await saveTokens(response);
    return response;
  },
  oauthChallenge: (provider) => request('/api/v1/auth/oauth/challenge', {
    method: 'POST',
    body: JSON.stringify({ provider }),
  }, false),
  socialLogin: async (payload) => {
    const response = await request('/api/v1/auth/oauth/sign-in', {
      method: 'POST',
      body: JSON.stringify(payload),
    }, false);
    await saveTokens(response);
    return response;
  },
  logout: async (expectedGeneration = getSessionGeneration()) => {
    const generation = expectedGeneration;
    if (generation !== getSessionGeneration()) throw accountChanged();
    const refreshToken = await getRefreshToken();
    if (generation !== getSessionGeneration()) throw accountChanged();
    let remoteRevoked = false;
    try {
      await request('/api/v1/auth/logout', {
        method: 'POST',
        body: JSON.stringify({ refresh_token: refreshToken }),
      }, false, null, generation);
      remoteRevoked = true;
    } catch (error) {
      if (error?.code === 'account_changed') throw error;
      // Signing out locally must remain possible when the server is offline.
    } finally {
      const cleared = await clearTokensForSession(generation);
      if (cleared === null || cleared !== getSessionGeneration()) throw accountChanged();
    }
    return { remoteRevoked };
  },
  logoutAll: async () => {
    const generation = getSessionGeneration();
    await request('/api/v1/auth/logout-all', { method: 'POST' }, true, null, generation);
    const cleared = await clearTokensForSession(generation);
    if (cleared === null || cleared !== getSessionGeneration()) throw accountChanged();
  },
  deleteAccount: async (reauthenticationToken) => {
    const generation = getSessionGeneration();
    const accountId = tokenUserId(await getAccessToken());
    if (generation !== getSessionGeneration() || !accountId) throw accountChanged();
    await request('/api/v1/profile', { method: 'DELETE', body: JSON.stringify({ reauthentication_token: reauthenticationToken }) }, true, null, generation);
    const cleared = await clearTokensForSession(generation);
    if (cleared === null || cleared !== getSessionGeneration()) throw accountChanged();
    await clearAccountSettings(accountId);
    if (cleared !== getSessionGeneration()) throw accountChanged();
  },
  identities: () => request('/api/v1/auth/identities'),
  reauthenticate: (payload) => request('/api/v1/auth/reauthenticate', {
    method: 'POST',
    body: JSON.stringify(payload),
  }),
  linkIdentity: (payload) => request('/api/v1/auth/identities', {
    method: 'POST',
    body: JSON.stringify(payload),
  }, false),
  profile: () => request('/api/v1/profile'),
  communityImpact: () => request('/api/v1/profile/community-impact'),
  preferences: (expectedUserId) => request('/api/v1/profile/preferences', {}, true, expectedUserId),
  updatePreferences: (payload, expectedUserId) => request('/api/v1/profile/preferences', { method: 'PATCH', body: JSON.stringify(payload) }, true, expectedUserId),
  nearby: (latitude, longitude, radiusMeters) => request(`/api/v1/feed/nearby?latitude=${encodeURIComponent(latitude)}&longitude=${encodeURIComponent(longitude)}&radius_meters=${encodeURIComponent(radiusMeters)}`),
  startSession: (payload) => request('/api/v1/parking-sessions', { method: 'POST', body: JSON.stringify(payload) }),
  activeSession: () => request('/api/v1/parking-sessions/active'),
  endSession: (id, shareOpenSpot) => request(`/api/v1/parking-sessions/${id}/end`, { method: 'PATCH', body: JSON.stringify({ share_open_spot: shareOpenSpot }) }),
  createEnforcementAlert: (payload) => request('/api/v1/enforcement-alerts', { method: 'POST', body: JSON.stringify(payload) }),
  verifyReport: (type, id, payload) => request(`/api/v1/${type === 'parking' ? 'parking-spots' : 'enforcement-alerts'}/${id}/verifications`, { method: 'POST', body: JSON.stringify(payload) }),
  notifications: () => request('/api/v1/notifications'),
  markNotificationRead: (id) => request(`/api/v1/notifications/${id}/read`, { method: 'PATCH' }),
  updatePushToken: (pushToken) => request('/api/v1/profile/push-token', {
    method: 'PATCH',
    body: JSON.stringify({ push_token: pushToken }),
  }),
};

export const normalizeFeed = (feed) => [
  ...(feed?.parking_spots || []).map((spot) => ({
    ...spot,
    type: 'parking',
    createdAt: spot.created_at,
    expiresAt: spot.expires_at,
    staleAt: spot.stale_at,
    confidence: Math.min(0.98, Math.max(0.1, 0.6 + (spot.verified_by_count || 0) * 0.035 - (spot.flagged_count || 0) * 0.045)),
    baseConfidence: 0.6,
    confirmations: spot.verified_by_count || 0,
    disputes: spot.flagged_count || 0,
    source: spot.report_source || 'community',
    active: spot.status === 'available',
  })),
  ...(feed?.enforcement_alerts || []).map((alert) => ({
    ...alert,
    type: alert.enforcement_type,
    createdAt: alert.created_at,
    expiresAt: alert.expires_at,
    confidence: Math.min(0.98, Math.max(0.1, 0.6 + (alert.verified_by_count || 0) * 0.035 - (alert.flagged_count || 0) * 0.045)),
    baseConfidence: 0.6,
    confirmations: alert.verified_by_count || 0,
    disputes: alert.flagged_count || 0,
    source: 'community',
    active: alert.status === 'active',
  })),
];
