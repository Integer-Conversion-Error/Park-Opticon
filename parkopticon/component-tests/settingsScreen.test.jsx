import React from 'react';
import { fireEvent, render, waitFor } from '@testing-library/react-native';
import SettingsScreen from '../src/screens/SettingsScreen';
import { DEFAULT_SETTINGS } from '../src/services/localStore';
import { loadCachedSettingsState, reconcileSettingsState, savePendingSettings } from '../src/services/settingsSync';

jest.mock('@expo/vector-icons', () => ({ Ionicons: () => null }));
jest.mock('@react-navigation/native', () => ({ useIsFocused: () => true }));
jest.mock('react-native-safe-area-context', () => ({ useSafeAreaInsets: () => ({ top: 0, bottom: 24, left: 0, right: 0 }) }));
jest.mock('../src/services/localStore', () => ({
  DEFAULT_SETTINGS: { notificationsEnabled: true, notificationRadiusMeters: 1000, askAboutEnforcementAfterParking: false, announceOpenSpotAfterUnparking: false },
}));
jest.mock('../src/services/settingsSync', () => ({
  loadCachedSettingsState: jest.fn(), reconcileSettingsState: jest.fn(), savePendingSettings: jest.fn(),
}));

beforeEach(() => {
  jest.clearAllMocks();
  loadCachedSettingsState.mockResolvedValue({ settings: DEFAULT_SETTINGS, available: true });
  reconcileSettingsState.mockResolvedValue({ settings: DEFAULT_SETTINGS, available: true });
  savePendingSettings.mockImplementation(async (value) => value);
});

test('a setting change is saved and queued for reconciliation', async () => {
  const view = await render(<SettingsScreen />);
  await waitFor(() => expect(loadCachedSettingsState).toHaveBeenCalled());
  await fireEvent(view.getByTestId('settings-share-open-spot-switch'), 'valueChange', true);
  await waitFor(() => expect(savePendingSettings).toHaveBeenCalledWith(expect.objectContaining({ announceOpenSpotAfterUnparking: true })));
});

test('local values appear even if reconciliation is still waiting for the network', async () => {
  loadCachedSettingsState.mockResolvedValue({ settings: { ...DEFAULT_SETTINGS, notificationsEnabled: false }, available: true });
  reconcileSettingsState.mockImplementation(() => new Promise(() => {}));
  const view = await render(<SettingsScreen />);
  await waitFor(() => expect(view.getByTestId('settings-notifications-switch').props.value).toBe(false));
});

test('local storage failures are visible', async () => {
  savePendingSettings.mockRejectedValue(new Error('disk full'));
  const view = await render(<SettingsScreen />);
  await fireEvent(view.getByTestId('settings-notifications-switch'), 'valueChange', false);
  await waitFor(() => expect(view.getByText('Couldn’t save your settings. Try again.')).toBeTruthy());
});

test('after saving an early edit, untouched settings refresh from the account', async () => {
  const refreshed = { ...DEFAULT_SETTINGS, notificationsEnabled: false, announceOpenSpotAfterUnparking: true };
  reconcileSettingsState.mockResolvedValueOnce({ settings: DEFAULT_SETTINGS, available: true }).mockResolvedValue({ settings: refreshed, available: true });
  const view = await render(<SettingsScreen />);
  await waitFor(() => expect(reconcileSettingsState).toHaveBeenCalledTimes(1));
  await fireEvent(view.getByTestId('settings-share-open-spot-switch'), 'valueChange', true);
  await waitFor(() => expect(savePendingSettings).toHaveBeenCalledWith({ announceOpenSpotAfterUnparking: true }));
  await waitFor(() => expect(view.getByTestId('settings-notifications-switch').props.value).toBe(false));
  expect(view.getByTestId('settings-share-open-spot-switch').props.value).toBe(true);
});

test('hides unknown account settings when the first fetch fails', async () => {
  loadCachedSettingsState.mockResolvedValue({ settings: DEFAULT_SETTINGS, available: false });
  reconcileSettingsState.mockResolvedValue({ settings: DEFAULT_SETTINGS, available: false });
  const view = await render(<SettingsScreen />);
  await waitFor(() => expect(view.getByText('Connect to load your settings.')).toBeTruthy());
  expect(view.queryByTestId('settings-notifications-switch')).toBeNull();
  expect(view.queryByTestId('settings-alert-radius')).toBeNull();
});
