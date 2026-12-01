import React from 'react';
import { fireEvent, render, waitFor } from '@testing-library/react-native';
import SettingsScreen from '../src/screens/SettingsScreen';
import { DEFAULT_SETTINGS } from '../src/services/localStore';
import { loadCachedSettings, reconcileSettings, savePendingSettings } from '../src/services/settingsSync';

jest.mock('@expo/vector-icons', () => ({ Ionicons: () => null }));
jest.mock('@react-navigation/native', () => ({ useIsFocused: () => true }));
jest.mock('react-native-safe-area-context', () => ({ useSafeAreaInsets: () => ({ top: 0, bottom: 24, left: 0, right: 0 }) }));
jest.mock('../src/services/localStore', () => ({
  DEFAULT_SETTINGS: { notificationsEnabled: true, notificationRadiusMeters: 1000, askAboutEnforcementAfterParking: false, announceOpenSpotAfterUnparking: false },
}));
jest.mock('../src/services/settingsSync', () => ({
  loadCachedSettings: jest.fn(), reconcileSettings: jest.fn(), savePendingSettings: jest.fn(),
}));

beforeEach(() => {
  jest.clearAllMocks();
  loadCachedSettings.mockResolvedValue(DEFAULT_SETTINGS);
  reconcileSettings.mockResolvedValue(DEFAULT_SETTINGS);
  savePendingSettings.mockImplementation(async (value) => value);
});

test('a setting change is saved and queued for reconciliation', async () => {
  const view = await render(<SettingsScreen />);
  await waitFor(() => expect(loadCachedSettings).toHaveBeenCalled());
  await fireEvent(view.getByTestId('settings-share-open-spot-switch'), 'valueChange', true);
  await waitFor(() => expect(savePendingSettings).toHaveBeenCalledWith(expect.objectContaining({ announceOpenSpotAfterUnparking: true })));
});

test('local values appear even if reconciliation is still waiting for the network', async () => {
  loadCachedSettings.mockResolvedValue({ ...DEFAULT_SETTINGS, notificationsEnabled: false });
  reconcileSettings.mockImplementation(() => new Promise(() => {}));
  const view = await render(<SettingsScreen />);
  await waitFor(() => expect(view.getByTestId('settings-notifications-switch').props.value).toBe(false));
});

test('local storage failures are visible', async () => {
  savePendingSettings.mockRejectedValue(new Error('disk full'));
  const view = await render(<SettingsScreen />);
  await fireEvent(view.getByTestId('settings-notifications-switch'), 'valueChange', false);
  await waitFor(() => expect(view.getByText('Couldn’t save your settings. Try again.')).toBeTruthy());
});
