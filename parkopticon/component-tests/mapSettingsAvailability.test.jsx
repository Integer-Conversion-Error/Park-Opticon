import React from 'react';
import { act, fireEvent, render, waitFor } from '@testing-library/react-native';
import { AppState } from 'react-native';
import MapScreen from '../src/screens/MapScreen';
import { api } from '../src/services/api';
import { getPrivateSession } from '../src/services/secureStorage';
import { getFastLocation } from '../src/services/locationService';
import { registerForPushNotifications } from '../src/services/pushNotifications';
import { loadCachedSettingsState, reconcileSettingsState } from '../src/services/settingsSync';
import { DEFAULT_SETTINGS } from '../src/services/localStore';

const mockShowModal = jest.fn();
jest.mock('@react-native-async-storage/async-storage', () => ({ __esModule: true, default: { getItem: jest.fn().mockResolvedValue(null), setItem: jest.fn(), removeItem: jest.fn() } }));
jest.mock('@expo/vector-icons', () => ({ Ionicons: () => null }));
jest.mock('@react-navigation/native', () => ({ useIsFocused: () => true }));
jest.mock('@react-navigation/bottom-tabs', () => ({ useBottomTabBarHeight: () => 70 }));
jest.mock('react-native-safe-area-context', () => ({ useSafeAreaInsets: () => ({ top: 0, bottom: 0, left: 0, right: 0 }) }));
jest.mock('expo-constants', () => ({ __esModule: true, default: { executionEnvironment: 'storeClient' } }));
jest.mock('expo-location', () => ({ reverseGeocodeAsync: jest.fn() }));
jest.mock('react-native-maps', () => {
  const React = require('react');
  const { View } = require('react-native');
  return { __esModule: true, default: React.forwardRef(({ children }, ref) => {
    React.useImperativeHandle(ref, () => ({ animateToRegion: jest.fn() }));
    return <View>{children}</View>;
  }) };
});
jest.mock('../src/components/ReportMarker', () => () => null);
jest.mock('../src/components/AppModal', () => ({ useAppModal: () => ({ showModal: mockShowModal }) }));
jest.mock('../src/services/mapConfiguration', () => ({ getMapConfigurationError: () => null }));
jest.mock('../src/services/settingsSync', () => ({ loadCachedSettingsState: jest.fn(), reconcileSettingsState: jest.fn() }));
jest.mock('../src/services/locationService', () => ({ getFastLocation: jest.fn() }));
jest.mock('../src/services/pushNotifications', () => ({ registerForPushNotifications: jest.fn() }));
jest.mock('../src/services/secureStorage', () => ({ getPrivateSession: jest.fn(), savePrivateSession: jest.fn(), clearPrivateSession: jest.fn() }));
jest.mock('../src/services/api', () => ({
  apiConfigured: true,
  apiAvailable: () => true,
  normalizeFeed: () => [],
  api: { nearby: jest.fn(), activeSession: jest.fn(), notifications: jest.fn(), updatePushToken: jest.fn(), endSession: jest.fn() },
}));

beforeEach(() => {
  jest.clearAllMocks();
  AppState.currentState = 'active';
  getPrivateSession.mockResolvedValue({ id: 'local-session', startedAt: new Date().toISOString(), latitude: 43.6, longitude: -79.4 });
  getFastLocation.mockResolvedValue({ coords: { latitude: 43.6, longitude: -79.4, accuracy: 20 }, timestamp: Date.now() });
  api.nearby.mockResolvedValue({});
  api.activeSession.mockResolvedValue(null);
  api.notifications.mockResolvedValue({ notifications: [] });
  api.updatePushToken.mockResolvedValue({});
  api.endSession.mockResolvedValue({});
  registerForPushNotifications.mockResolvedValue('test-push-token');
});

test('unknown settings do not request push permission or show an empty live feed', async () => {
  loadCachedSettingsState.mockResolvedValue({ settings: DEFAULT_SETTINGS, available: false });
  reconcileSettingsState.mockResolvedValue({ settings: DEFAULT_SETTINGS, available: false });
  const view = await render(<MapScreen navigation={{ navigate: jest.fn() }} />);
  await waitFor(() => expect(view.getByText('Alerts unavailable')).toBeTruthy());
  expect(view.getByText('Nearby reports unavailable')).toBeTruthy();
  expect(registerForPushNotifications).not.toHaveBeenCalled();
  expect(api.updatePushToken).not.toHaveBeenCalled();
  expect(api.nearby).not.toHaveBeenCalled();
});

test('unknown sharing preference asks the user before unpark', async () => {
  loadCachedSettingsState.mockResolvedValue({ settings: DEFAULT_SETTINGS, available: false });
  reconcileSettingsState.mockResolvedValue({ settings: DEFAULT_SETTINGS, available: false });
  const view = await render(<MapScreen navigation={{ navigate: jest.fn() }} />);
  await waitFor(() => expect(view.getByText('Unpark')).toBeTruthy());
  await fireEvent.press(view.getByText('Unpark'));
  expect(mockShowModal).toHaveBeenCalledWith('Unpark', expect.stringContaining('sharing preference'), [
    expect.objectContaining({ text: 'Unpark', onPress: expect.any(Function) }),
    expect.objectContaining({ text: 'Unpark & share', onPress: expect.any(Function) }),
  ]);
  expect(api.endSession).not.toHaveBeenCalled();
});

test('cached preferences control push registration and nearby radius', async () => {
  const settings = { ...DEFAULT_SETTINGS, notificationsEnabled: false, notificationRadiusMeters: 500 };
  loadCachedSettingsState.mockResolvedValue({ settings, available: true });
  reconcileSettingsState.mockResolvedValue({ settings, available: true });
  const view = await render(<MapScreen navigation={{ navigate: jest.fn() }} />);
  await waitFor(() => expect(api.nearby).toHaveBeenCalledWith(43.6, -79.4, 500));
  await waitFor(() => expect(view.getByText('Alerts off')).toBeTruthy());
  expect(api.nearby.mock.calls.every(([, , radius]) => radius === 500)).toBe(true);
  expect(registerForPushNotifications).not.toHaveBeenCalled();
});

test('known enabled settings allow normal parking alert registration', async () => {
  loadCachedSettingsState.mockResolvedValue({ settings: DEFAULT_SETTINGS, available: true });
  reconcileSettingsState.mockResolvedValue({ settings: DEFAULT_SETTINGS, available: true });
  await render(<MapScreen navigation={{ navigate: jest.fn() }} />);
  await waitFor(() => expect(api.updatePushToken).toHaveBeenCalledWith('test-push-token'));
});

test.each([['Unpark', false], ['Unpark & share', true]])('unknown preference honors the explicit %s choice', async (label, share) => {
  loadCachedSettingsState.mockResolvedValue({ settings: DEFAULT_SETTINGS, available: false });
  reconcileSettingsState.mockResolvedValue({ settings: DEFAULT_SETTINGS, available: false });
  const view = await render(<MapScreen navigation={{ navigate: jest.fn() }} />);
  await waitFor(() => expect(view.getByText('Unpark')).toBeTruthy());
  await fireEvent.press(view.getByText('Unpark'));
  const action = mockShowModal.mock.calls[0][2].find((item) => item.text === label);
  const realSetTimeout = global.setTimeout;
  const timeout = jest.spyOn(global, 'setTimeout').mockImplementation((callback, delay, ...args) => (
    delay === 3500 ? 0 : realSetTimeout(callback, delay, ...args)
  ));
  await act(async () => action.onPress());
  timeout.mockRestore();
  expect(api.endSession).toHaveBeenCalledWith('local-session', share);
  expect(api.nearby).not.toHaveBeenCalled();
});

test('loads the saved radius after settings become available', async () => {
  let release;
  loadCachedSettingsState.mockResolvedValue({ settings: DEFAULT_SETTINGS, available: false });
  reconcileSettingsState.mockImplementation(() => new Promise((resolve) => { release = resolve; }));
  await render(<MapScreen navigation={{ navigate: jest.fn() }} />);
  await waitFor(() => expect(release).toBeDefined());
  expect(api.nearby).not.toHaveBeenCalled();
  expect(registerForPushNotifications).not.toHaveBeenCalled();
  const settings = { ...DEFAULT_SETTINGS, notificationsEnabled: false, notificationRadiusMeters: 750 };
  loadCachedSettingsState.mockResolvedValue({ settings, available: true });
  reconcileSettingsState.mockResolvedValue({ settings, available: true });
  await act(async () => release({ settings, available: true }));
  await waitFor(() => expect(api.nearby).toHaveBeenCalledWith(43.6, -79.4, 750));
  expect(registerForPushNotifications).not.toHaveBeenCalled();
});

test('an offline nearby feed does not prevent restoring the parked session', async () => {
  loadCachedSettingsState.mockResolvedValue({ settings: DEFAULT_SETTINGS, available: true });
  reconcileSettingsState.mockResolvedValue({ settings: DEFAULT_SETTINGS, available: true });
  api.nearby.mockRejectedValue(new Error('offline'));
  const view = await render(<MapScreen navigation={{ navigate: jest.fn() }} />);
  await waitFor(() => expect(view.getByText('Unpark')).toBeTruthy());
  await waitFor(() => expect(view.getByText('Parked · saved locally')).toBeTruthy());
  expect(view.getByText('Nearby reports unavailable')).toBeTruthy();
  expect(view.queryByText('0 nearby reports')).toBeNull();
});
