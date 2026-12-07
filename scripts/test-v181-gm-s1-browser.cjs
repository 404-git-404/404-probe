'use strict';
const {test} = require('node:test');
const assert = require('node:assert/strict');
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');
const HardwarePanel = require('../web/static/hardware-panel.js');

const GiB = 2 ** 30;
const NOW = Date.now();

test('v1.8.1 GM-S1 unit: pickVolumeMounts prefers / then shortest path and preserves other mount order', () => {
  assert.deepEqual(HardwarePanel.pickVolumeMounts(['/', '/var/lib/404-probe', '/var/tmp']), {
    primary: '/',
    others: ['/var/lib/404-probe', '/var/tmp'],
  });
  assert.deepEqual(HardwarePanel.pickVolumeMounts(['/var/lib/404-probe', '/', '/var/tmp']), {
    primary: '/',
    others: ['/var/lib/404-probe', '/var/tmp'],
  });
  assert.deepEqual(HardwarePanel.pickVolumeMounts(['/var/lib/404-probe', '/var/tmp']), {
    primary: '/var/tmp',
    others: ['/var/lib/404-probe'],
  });
  assert.deepEqual(HardwarePanel.pickVolumeMounts(['/data']), {
    primary: '/data',
    others: [],
  });
  assert.deepEqual(HardwarePanel.pickVolumeMounts(['/', '/']), {
    primary: '/',
    others: [],
  });
  assert.deepEqual(HardwarePanel.pickVolumeMounts([]), {
    primary: null,
    others: [],
  });
});

test('v1.8.1 GM-S1 unit: summarizeMountedUsage deduplicates per volume and by (used, total) for unclaimed/legacy', () => {
  // 1. Single partition with 3 mounts (systemd sandbox) -> counted once
  const singleDisk = [
    {
      device: 'vda',
      size_bytes: 20 * GiB,
      volumes: [
        {device: 'vda', kind: 'disk'},
        {device: 'vda1', parent: 'vda', kind: 'partition', fs: 'ext4', mounts: ['/', '/var/lib/404-probe', '/var/tmp']},
      ],
    },
  ];
  const singleUsage = new Map([
    ['/', {used: 5.2 * GiB, total: 19.5 * GiB}],
    ['/var/lib/404-probe', {used: 5.2 * GiB, total: 19.5 * GiB}],
    ['/var/tmp', {used: 5.2 * GiB, total: 19.5 * GiB}],
  ]);
  assert.deepEqual(HardwarePanel.summarizeMountedUsage(singleDisk, singleUsage), {
    used: 5.2 * GiB,
    total: 19.5 * GiB,
  });

  // 2. Whole-disk direct mount (kind === 'disk') with multiple mounts -> counted once
  const wholeDisk = [
    {
      device: 'sdb',
      size_bytes: 50 * GiB,
      volumes: [
        {device: 'sdb', kind: 'disk', fs: 'ext4', mounts: ['/data/sub', '/data']},
      ],
    },
  ];
  const wholeUsage = new Map([
    ['/data', {used: 12 * GiB, total: 50 * GiB}],
    ['/data/sub', {used: 12 * GiB, total: 50 * GiB}],
  ]);
  assert.deepEqual(HardwarePanel.summarizeMountedUsage(wholeDisk, wholeUsage), {
    used: 12 * GiB,
    total: 50 * GiB,
  });

  // 3. Two disks with one partition each (even with identical used/total) -> summed
  const twoDisks = [
    {
      device: 'vda',
      size_bytes: 20 * GiB,
      volumes: [
        {device: 'vda', kind: 'disk'},
        {device: 'vda1', parent: 'vda', kind: 'partition', fs: 'ext4', mounts: ['/', '/var/lib/404-probe']},
      ],
    },
    {
      device: 'vdb',
      size_bytes: 20 * GiB,
      volumes: [
        {device: 'vdb', kind: 'disk'},
        {device: 'vdb1', parent: 'vdb', kind: 'partition', fs: 'ext4', mounts: ['/data']},
      ],
    },
  ];
  const twoUsage = new Map([
    ['/', {used: 5 * GiB, total: 20 * GiB}],
    ['/var/lib/404-probe', {used: 5 * GiB, total: 20 * GiB}],
    ['/data', {used: 5 * GiB, total: 20 * GiB}],
  ]);
  assert.deepEqual(HardwarePanel.summarizeMountedUsage(twoDisks, twoUsage), {
    used: 10 * GiB,
    total: 40 * GiB,
  });

  // 4. Primary mount missing from usageByMount -> falls back to next mount with usage
  const fallbackUsage = new Map([
    ['/var/lib/404-probe', {used: 3 * GiB, total: 15 * GiB}],
    ['/var/tmp', {used: 3 * GiB, total: 15 * GiB}],
  ]);
  assert.deepEqual(HardwarePanel.summarizeMountedUsage(singleDisk, fallbackUsage), {
    used: 3 * GiB,
    total: 15 * GiB,
  });

  // 5. Unclaimed volume_usage entries alongside physical_disks -> dedup identical (used, total)
  const mixedUsage = new Map([
    ['/', {used: 5 * GiB, total: 20 * GiB}],
    ['/var/lib/404-probe', {used: 5 * GiB, total: 20 * GiB}],
    ['/mnt/nfs-a', {used: 8 * GiB, total: 100 * GiB}],
    ['/mnt/nfs-b', {used: 8 * GiB, total: 100 * GiB}],
    ['/mnt/other', {used: 2 * GiB, total: 10 * GiB}],
  ]);
  assert.deepEqual(HardwarePanel.summarizeMountedUsage(singleDisk, mixedUsage), {
    used: 15 * GiB,
    total: 130 * GiB,
  });

  // 6. Legacy hw.disks (no physical_disks) -> dedup identical (used, total)
  const legacyUsage = new Map([
    ['/', {used: 5.2 * GiB, total: 19.5 * GiB}],
    ['/var/lib/404-probe', {used: 5.2 * GiB, total: 19.5 * GiB}],
    ['/var/tmp', {used: 5.2 * GiB, total: 19.5 * GiB}],
    ['/data', {used: 10 * GiB, total: 40 * GiB}],
  ]);
  assert.deepEqual(HardwarePanel.summarizeMountedUsage([], legacyUsage), {
    used: 15.2 * GiB,
    total: 59.5 * GiB,
  });
});

async function openPage(browser, fixture) {
  const context = await browser.newContext({viewport: {width: 1440, height: 920}, locale: 'zh-CN'});
  await context.route('**/*', route => {
    const url = new URL(route.request().url());
    if (url.origin !== fixture.base) return route.abort();
    return route.continue();
  });
  const page = await context.newPage();
  page.setDefaultTimeout(20000);
  const errors = [];
  page.on('pageerror', err => errors.push(err.message));
  await page.goto(fixture.base);
  await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready());
  await page.waitForFunction(() => !renderFrame);
  return {context, page, errors};
}

function makeBaseDetails(physicalDisks) {
  return {
    arch: 'amd64',
    cpu_sockets: 1,
    physical_cores: 2,
    cpu_threads: 2,
    frequency_mhz: 2400,
    physical_disks: physicalDisks,
    physical_nics: [{name: 'eth0', driver: 'virtio_net', speed_mbps: 1000, mtu: 1500, state: 'up'}],
    virtualization: 'kvm',
  };
}

test('v1.8.1 GM-S1 browser: hardware disk mounted total dedup and multi-mount row folding', {timeout: 120000}, async t => {
  const detailsMap = new Map();
  const fixture = await start({
    n: 5,
    handle({req, url, json}) {
      if (url.pathname === '/api/v1/web/version') {
        json({version: 'v1.8.1', upgrade_eligible: true});
        return true;
      }
      if (url.pathname === '/api/v1/web/scores') {
        json({computed_at: NOW, server_now: NOW, items: {}});
        return true;
      }
      const match = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})$/.exec(url.pathname);
      if (match && req.method === 'GET') {
        const detail = detailsMap.get(match[1]);
        if (detail) {
          json(detail);
          return true;
        }
      }
      return false;
    },
  });
  t.after(() => fixture.close());

  const items = fixture.state.items;
  const names = [
    '01-Sandbox-TripleMount',
    '02-TwoDisks-Distinct',
    '03-TwoDisks-SameSize',
    '04-WholeDisk-MultiMount',
    '05-Legacy-TripleMount',
  ];
  for (let i = 0; i < names.length; i++) {
    items[i].name = names[i];
    items[i].version = 'v1.8.1';
    items[i].online = true;
  }

  // Device 0: 1 disk, 1 partition with 3 mounts (/, /var/lib/404-probe, /var/tmp) and same usage
  items[0].state.volume_usage = [
    {mount: '/var/lib/404-probe', used_bytes: 5.2 * GiB, total_bytes: 19.5 * GiB},
    {mount: '/', used_bytes: 5.2 * GiB, total_bytes: 19.5 * GiB},
    {mount: '/var/tmp', used_bytes: 5.2 * GiB, total_bytes: 19.5 * GiB},
  ];
  detailsMap.set(ID(0), {
    ...structuredClone(items[0]),
    hardware: {
      cpu_model: 'AMD EPYC 7763',
      cpu_cores: 2,
      collected_at: NOW - 60000,
      details: makeBaseDetails([
        {
          device: 'vda',
          size_bytes: 20 * GiB,
          interface: 'virtio',
          unused: false,
          empty: false,
          volumes: [
            {device: 'vda', kind: 'disk'},
            {device: 'vda1', parent: 'vda', kind: 'partition', fs: 'ext4', mounts: ['/var/lib/404-probe', '/', '/var/tmp']},
          ],
        },
      ]),
      disks: [],
      benchmark: {enabled: false, state: 'disabled', history: []},
    },
  });

  // Device 1: 2 disks, 1 partition each with distinct sizes
  items[1].state.volume_usage = [
    {mount: '/', used_bytes: 10 * GiB, total_bytes: 40 * GiB},
    {mount: '/data', used_bytes: 25 * GiB, total_bytes: 100 * GiB},
  ];
  detailsMap.set(ID(1), {
    ...structuredClone(items[1]),
    hardware: {
      cpu_model: 'AMD EPYC 7763',
      cpu_cores: 2,
      collected_at: NOW - 60000,
      details: makeBaseDetails([
        {
          device: 'vda',
          size_bytes: 40 * GiB,
          interface: 'virtio',
          unused: false,
          empty: false,
          volumes: [
            {device: 'vda', kind: 'disk'},
            {device: 'vda1', parent: 'vda', kind: 'partition', fs: 'ext4', mounts: ['/']},
          ],
        },
        {
          device: 'vdb',
          size_bytes: 100 * GiB,
          interface: 'virtio',
          unused: false,
          empty: false,
          volumes: [
            {device: 'vdb', kind: 'disk'},
            {device: 'vdb1', parent: 'vdb', kind: 'partition', fs: 'xfs', mounts: ['/data']},
          ],
        },
      ]),
      disks: [],
      benchmark: {enabled: false, state: 'disabled', history: []},
    },
  });

  // Device 2: 2 disks, 1 partition each with identical used/total (and vda1 also bind-mounted)
  items[2].state.volume_usage = [
    {mount: '/', used_bytes: 5 * GiB, total_bytes: 20 * GiB},
    {mount: '/var/lib/404-probe', used_bytes: 5 * GiB, total_bytes: 20 * GiB},
    {mount: '/data', used_bytes: 5 * GiB, total_bytes: 20 * GiB},
  ];
  detailsMap.set(ID(2), {
    ...structuredClone(items[2]),
    hardware: {
      cpu_model: 'AMD EPYC 7763',
      cpu_cores: 2,
      collected_at: NOW - 60000,
      details: makeBaseDetails([
        {
          device: 'vda',
          size_bytes: 20 * GiB,
          interface: 'virtio',
          unused: false,
          empty: false,
          volumes: [
            {device: 'vda', kind: 'disk'},
            {device: 'vda1', parent: 'vda', kind: 'partition', fs: 'ext4', mounts: ['/', '/var/lib/404-probe']},
          ],
        },
        {
          device: 'vdb',
          size_bytes: 20 * GiB,
          interface: 'virtio',
          unused: false,
          empty: false,
          volumes: [
            {device: 'vdb', kind: 'disk'},
            {device: 'vdb1', parent: 'vdb', kind: 'partition', fs: 'ext4', mounts: ['/data']},
          ],
        },
      ]),
      disks: [],
      benchmark: {enabled: false, state: 'disabled', history: []},
    },
  });

  // Device 3: whole-disk direct mount (kind === 'disk') with multiple mounts
  items[3].state.volume_usage = [
    {mount: '/mnt/data/app', used_bytes: 12 * GiB, total_bytes: 50 * GiB},
    {mount: '/mnt/data', used_bytes: 12 * GiB, total_bytes: 50 * GiB},
  ];
  detailsMap.set(ID(3), {
    ...structuredClone(items[3]),
    hardware: {
      cpu_model: 'AMD EPYC 7763',
      cpu_cores: 2,
      collected_at: NOW - 60000,
      details: makeBaseDetails([
        {
          device: 'sdb',
          size_bytes: 50 * GiB,
          interface: 'SCSI',
          unused: false,
          empty: false,
          volumes: [
            {device: 'sdb', kind: 'disk', fs: 'ext4', mounts: ['/mnt/data/app', '/mnt/data']},
          ],
        },
      ]),
      disks: [],
      benchmark: {enabled: false, state: 'disabled', history: []},
    },
  });

  // Device 4: legacy hw.disks only with 3 duplicate mounts
  items[4].state.volume_usage = [];
  detailsMap.set(ID(4), {
    ...structuredClone(items[4]),
    hardware: {
      cpu_model: 'AMD EPYC 7763',
      cpu_cores: 2,
      collected_at: NOW - 60000,
      disks: [
        {mount: '/', fs: 'ext4', total: 19.5 * GiB, used: 5.2 * GiB, device: 'vda'},
        {mount: '/var/lib/404-probe', fs: 'ext4', total: 19.5 * GiB, used: 5.2 * GiB, device: 'vda'},
        {mount: '/var/tmp', fs: 'ext4', total: 19.5 * GiB, used: 5.2 * GiB, device: 'vda'},
      ],
      benchmark: {enabled: false, state: 'disabled', history: []},
    },
  });

  const {launch} = require('./lib/v11-panel-fixture.cjs');
  const browser = await launch();
  t.after(() => browser.close());

  const {context, page, errors} = await openPage(browser, fixture);
  t.after(() => context.close());

  async function openHardwareFor(agentId) {
    const card = page.locator(`.agent-card[data-agent-id="${agentId}"]`);
    await card.waitFor();
    await card.locator('.detail-toggle').click();
    const details = page.locator('#device-details[open]');
    await details.waitFor();
    await details.locator('#details-tab-hardware').click();
    const hwPane = details.locator('#details-pane-hardware');
    await hwPane.locator('.hw-disks-table').waitFor();
    return {details, hwPane};
  }

  async function closeDetails(details) {
    await page.keyboard.press('Escape');
    await details.waitFor({state: 'hidden'});
  }

  // Case 1: Single disk, 1 partition mounted at 3 paths -> total counted once, table shows only 1 child row `/` with tooltip
  {
    const {details, hwPane} = await openHardwareFor(ID(0));
    const summary = await hwPane.locator('.hw-disks-summary').textContent();
    assert.equal(summary, '1 块 · 已挂载合计 5.20 GiB / 19.5 GiB');
    const childRows = hwPane.locator('.hw-disks-table tbody tr.hw-disk-child-row');
    assert.equal(await childRows.count(), 1);
    const row = childRows.first();
    assert.equal((await row.locator('.hw-disk-mount-path').textContent()).trim(), '/');
    assert.equal(await row.getAttribute('title'), '同一分区还挂载在：/var/lib/404-probe、/var/tmp');
    assert.doesNotMatch(await hwPane.locator('.hw-disks-table').textContent(), /\/var\/lib\/404-probe/);
    assert.doesNotMatch(await hwPane.locator('.hw-disks-table').textContent(), /\/var\/tmp/);
    await closeDetails(details);
  }

  // Case 2: Two disks, 1 partition each -> total is sum of both, single-mount rows have no title
  {
    const {details, hwPane} = await openHardwareFor(ID(1));
    const summary = await hwPane.locator('.hw-disks-summary').textContent();
    assert.equal(summary, '2 块 · 已挂载合计 35.0 GiB / 140 GiB');
    const childRows = hwPane.locator('.hw-disks-table tbody tr.hw-disk-child-row');
    assert.equal(await childRows.count(), 2);
    assert.equal((await childRows.nth(0).locator('.hw-disk-mount-path').textContent()).trim(), '/');
    assert.equal(await childRows.nth(0).getAttribute('title'), null);
    assert.equal((await childRows.nth(1).locator('.hw-disk-mount-path').textContent()).trim(), '/data');
    assert.equal(await childRows.nth(1).getAttribute('title'), null);
    await closeDetails(details);
  }

  // Case 3: Two disks with identical used/total -> per-volume dedup keeps both disks summed while folding vda1 bind mount
  {
    const {details, hwPane} = await openHardwareFor(ID(2));
    const summary = await hwPane.locator('.hw-disks-summary').textContent();
    assert.equal(summary, '2 块 · 已挂载合计 10.0 GiB / 40.0 GiB');
    const childRows = hwPane.locator('.hw-disks-table tbody tr.hw-disk-child-row');
    assert.equal(await childRows.count(), 2);
    assert.equal(await childRows.nth(0).getAttribute('title'), '同一分区还挂载在：/var/lib/404-probe');
    assert.equal(await childRows.nth(1).getAttribute('title'), null);
    await closeDetails(details);
  }

  // Case 4: Whole-disk direct mount with 2 mounts -> total counted once, main row shows shorter mount and tooltip
  {
    const {details, hwPane} = await openHardwareFor(ID(3));
    const summary = await hwPane.locator('.hw-disks-summary').textContent();
    assert.equal(summary, '1 块 · 已挂载合计 12.0 GiB / 50.0 GiB');
    assert.equal(await hwPane.locator('.hw-disks-table tbody tr.hw-disk-child-row').count(), 0);
    const physRow = hwPane.locator('.hw-disks-table tbody tr.hw-disk-phys-row').first();
    assert.equal((await physRow.locator('.hw-disk-mount-path').textContent()).trim(), '/mnt/data');
    assert.equal(await physRow.getAttribute('title'), '同一分区还挂载在：/mnt/data/app');
    await closeDetails(details);
  }

  // Case 5: Legacy hw.disks fallback with identical (used, total) -> total counted once
  {
    const {details, hwPane} = await openHardwareFor(ID(4));
    const summary = await hwPane.locator('.hw-disks-summary').textContent();
    assert.equal(summary, '3 块 · 已挂载合计 5.20 GiB / 19.5 GiB');
    await closeDetails(details);
  }

  assert.deepEqual(errors, []);
});
