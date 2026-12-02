# Prelaunch audit

**Updated:** 2026-12-01

The repository contains the core driver flows, API, durable alert worker, and
admin portal. Code and automated tests alone do not establish readiness for a
public launch. Track actual deployment and device evidence separately.

## Before release

1. Configure public HTTPS, trusted proxies, production secrets, restricted
   Maps and OAuth credentials, Resend, and Expo push credentials. Verify the
   release builds against the intended backend.
2. Run the live Android and iOS sign-in and push scenarios in
   [issue #1](https://github.com/Integer-Conversion-Error/Park-Opticon/issues/1),
   and test password recovery using a real test mailbox.
3. Configure external availability, backup, disk, database, and worker alerts;
   perform an encrypted off-host backup and isolated restore drill. See
   [self-hosting](../backend/SELF_HOSTING.md).
4. Run the documented end-to-end journey covering authentication, admin MFA,
   location permission, parking, reports, notification delivery and recovery.
   Validate app store configuration and privacy disclosures.

## Remaining product and scale work

- Expo provider acceptance does not prove device delivery; receipt polling is
  not implemented. Monitor delivery failures and validate on devices.
- Signing out on one device currently disables push registrations for all
  devices on that account. Other devices must register again to receive alerts.
- Photo upload/storage, ticket appeals, and direct client database access are
  outside the current MVP.
- Account deletion removes photo records from the database; any historical
  external photo objects and backups need separate retention procedures.
- The backend has a separate enforcement-alert preference that the mobile
  settings screen does not currently expose independently.
- Load-test queue fan-out and shared rate limiting with realistic traffic;
  tune database retention and autovacuum from observed data.

The mobile navigation contains Map and Account, with Settings as a secondary
screen. Account profile and community impact use backend data. Mobile unit and
component tests, PostGIS integration tests, and CI are present; their existence
is not a substitute for the release checks above.
