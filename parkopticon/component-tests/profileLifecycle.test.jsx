import React from 'react';
import { act, fireEvent, render, userEvent, waitFor } from '@testing-library/react-native';
import ProfileScreen from '../src/screens/ProfileScreen';
import { api } from '../src/services/api';
import { emitSignedOut } from '../src/services/authEvents';
import { useAppModal } from '../src/components/AppModal';

jest.mock('@expo/vector-icons', () => ({ Ionicons: () => null }));
jest.mock('react-native-safe-area-context', () => ({ useSafeAreaInsets: () => ({ top: 0, bottom: 0, left: 0, right: 0 }) }));
jest.mock('@react-navigation/native', () => ({ useIsFocused: () => true }));
jest.mock('@react-navigation/bottom-tabs', () => ({ useBottomTabBarHeight: () => 56 }));
jest.mock('../src/services/api', () => ({ apiAvailable: () => true, api: { profile: jest.fn(), communityImpact: jest.fn(), identities: jest.fn(), reauthenticate: jest.fn(), deleteAccount: jest.fn(), logoutAll: jest.fn(), logout: jest.fn(), updatePushToken: jest.fn() } }));
jest.mock('../src/services/secureStorage', () => ({ getSessionGeneration: () => 1 }));
jest.mock('../src/services/authEvents', () => ({ emitSignedOut: jest.fn() }));
jest.mock('../src/services/socialAuth', () => ({ getSocialAuthPayload: jest.fn(), isGoogleSignInSupported: () => false, isSocialAuthCancelled: () => false, socialProviderLabels: { google: 'Google', apple: 'Apple' } }));
jest.mock('../src/components/AppModal', () => ({ useAppModal: jest.fn() }));

const showModal = jest.fn();
beforeEach(() => {
  jest.clearAllMocks();
  useAppModal.mockReturnValue({ showModal });
  api.profile.mockResolvedValue({ id: 'driver', email: 'driver@example.com', username: 'driver', mfa_enabled: false });
  api.communityImpact.mockResolvedValue({});
  api.identities.mockResolvedValue({ identities: [], password_available: true });
  api.reauthenticate.mockResolvedValue({ reauthentication_token: 'fresh-proof' });
  api.deleteAccount.mockResolvedValue();
  api.logoutAll.mockResolvedValue();
  api.logout.mockResolvedValue({ remoteRevoked: true });
  api.updatePushToken.mockResolvedValue();
});

test('account deletion requires confirmation and fresh password proof before sign out', async () => {
  const view = await render(<ProfileScreen navigation={{ navigate: jest.fn() }} />);
  await waitFor(() => expect(view.getByText('driver@example.com')).toBeTruthy());
  await waitFor(() => expect(api.identities).toHaveBeenCalled());
  await userEvent.press(view.getByText('Delete account'));
  const dialog = showModal.mock.calls.find(([title]) => title === 'Delete account?');
  expect(dialog[1]).toMatch(/reports will remain without your identity/i);
  await act(async () => { await dialog[2].find((button) => button.text === 'Continue').onPress(); });
  await fireEvent.changeText(view.getByLabelText('Current password'), 'my-password');
  await userEvent.press(view.getByText('Verify and continue'));
  await waitFor(() => expect(api.reauthenticate).toHaveBeenCalledWith({ password: 'my-password', purpose: 'delete' }));
  await waitFor(() => expect(api.deleteAccount).toHaveBeenCalledWith('fresh-proof'));
  expect(emitSignedOut).toHaveBeenCalled();
});

test('sign out everywhere revokes the account before leaving', async () => {
  const view = await render(<ProfileScreen navigation={{ navigate: jest.fn() }} />);
  await userEvent.press(view.getByText('Sign out everywhere'));
  const dialog = showModal.mock.calls.find(([title]) => title === 'Sign out everywhere?');
  await act(async () => { await dialog[2].find((button) => button.text === 'Sign out').onPress(); });
  expect(api.logoutAll).toHaveBeenCalled();
  expect(emitSignedOut).toHaveBeenCalled();
});

test('offline sign out leaves the account and explains that server revocation failed', async () => {
  api.updatePushToken.mockRejectedValue(new Error('offline'));
  api.logout.mockResolvedValue({ remoteRevoked: false });
  const view = await render(<ProfileScreen navigation={{ navigate: jest.fn() }} />);
  await userEvent.press(view.getByLabelText('Sign out'));
  const dialog = showModal.mock.calls.find(([title]) => title === 'Sign out');
  await act(async () => { await dialog[2].find((button) => button.text === 'Sign out').onPress(); });
  expect(api.logout).toHaveBeenCalledWith(1);
  expect(emitSignedOut).toHaveBeenCalled();
  expect(showModal).toHaveBeenCalledWith('Signed out', expect.stringContaining('server session could not be revoked'));
});

test('local credential cleanup failure stays signed in and is visible', async () => {
  api.logout.mockRejectedValue(new Error('secure storage error'));
  const view = await render(<ProfileScreen navigation={{ navigate: jest.fn() }} />);
  await userEvent.press(view.getByLabelText('Sign out'));
  const dialog = showModal.mock.calls.find(([title]) => title === 'Sign out');
  await act(async () => { await dialog[2].find((button) => button.text === 'Sign out').onPress(); });
  expect(emitSignedOut).not.toHaveBeenCalled();
  expect(showModal).toHaveBeenCalledWith('Could not sign out', expect.stringContaining('local session'));
});

test('a changed account is not signed out after a stale push update', async () => {
  api.updatePushToken.mockRejectedValue({ code: 'account_changed' });
  const view = await render(<ProfileScreen navigation={{ navigate: jest.fn() }} />);
  await userEvent.press(view.getByLabelText('Sign out'));
  const dialog = showModal.mock.calls.find(([title]) => title === 'Sign out');
  await act(async () => { await dialog[2].find((button) => button.text === 'Sign out').onPress(); });
  expect(api.logout).not.toHaveBeenCalled();
  expect(emitSignedOut).not.toHaveBeenCalled();
});
