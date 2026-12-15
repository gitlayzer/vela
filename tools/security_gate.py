"""Mandatory isolated security regressions. Missing, skipped or failed tests fail the gate."""
import json
import os
from pathlib import Path
import re
import subprocess
import sys

REQUIRED = {
    'TestAccessRoleMatrix': 'Existing role and method matrix',
    'TestAccessIdentityAndScope': 'Account identity and namespace scope',
    'TestAccessPersistenceAndRevocation': 'App grant persistence and revocation',
    'TestUsersAndDesignatedReview': 'User management and assigned approvals',
    'TestBackupRoundTripControlAndManagement': 'Encrypted backup and management round trip',
    'TestSecurityDevices': 'Device ownership, activity and revocation',
    'TestSecurityAuditRole': 'Audit-only role, history isolation and retention',
    'TestSecurityLockAlerts': 'Account lock, deduplication and fake delivery',
    'TestSecuritySensitivePaths': 'Sensitive data, app access and audited reveal',
    'TestSecuritySchemaTwo': 'Schema 2 migration and archive',
    'TestUpgradeFromSchemaOne': 'Schema 1 migration',
    'TestRestorePreviousPostgresArchive': 'Schema 1 archive',
    'TestGrantFile': 'Runtime database privileges',
    'TestConsoleSessionLifecycle': 'Browser session lifecycle',
    'TestConsoleOriginAndBinding': 'Cookie and origin isolation',
    'TestSecurityBrowser': 'Chrome security workflows',
}


def evaluate(events):
    results = dict.fromkeys(REQUIRED, 'missing')
    for event in events:
        name, action = event.get('Test'), event.get('Action')
        if name in results and action in ('pass', 'skip', 'fail'):
            results[name] = action if results[name] == 'missing' else 'duplicate'
    return results


def main():
    env = dict(os.environ, VELA_SECURITY_BROWSER='1', VELA_TEST_DATABASE_URL='',
               VELA_QA_BROWSER='', VELA_LOAD='0', GOWORK='off')
    run = subprocess.run(['go', 'test', '-json', '-tags', 'wasmqa', '-count=1', '-mod=readonly',
                          '-timeout=5m', '-run', '^(' + '|'.join(REQUIRED) + ')$', '.'],
                         cwd=Path(__file__).resolve().parents[1], env=env, capture_output=True)
    # Summarize only known test identifiers and states. Never forward raw process output.
    events = [json.loads(line) for line in run.stdout.splitlines() if line.startswith(b'{')]
    results = evaluate(events)
    summary = ['## Security regressions · PGlite + Chrome', '', '| Check | Result |', '|---|---|']
    for name, state in results.items():
        summary.append(f'| {REQUIRED[name]} (`{name}`) | {state} |')
        if state == 'fail':
            for event in events:
                match = re.match(r'\s*([a-z0-9_]+_test\.go:\d+):', event.get('Output', ''))
                if event.get('Test') == name and match:
                    print(name, match[1])
    text = '\n'.join(summary) + '\n'
    print(text)
    if os.getenv('GITHUB_STEP_SUMMARY'):
        with open(os.environ['GITHUB_STEP_SUMMARY'], 'a', encoding='utf8') as report:
            report.write(text)
    if run.returncode or any(state != 'pass' for state in results.values()):
        sys.exit('Security gate failed: run the named tests with -tags wasmqa and VELA_SECURITY_BROWSER=1')


if __name__ == '__main__':
    main()
