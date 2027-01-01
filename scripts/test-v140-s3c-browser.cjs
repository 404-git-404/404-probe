'use strict';
const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {start,ID} = require('./lib/v110-dashboard-fixture.cjs');

const expected = ['SSS','SS','S','A','B','C','D','none'];
const points = [98,92,87,80,71,58,44,null];
const now = Date.now();
const day = 86400000;
const part = (key,score,weight,reason) => ({key,score,weight,effective_weight:reason?0:weight,reason});
const fixtureScore = i => {
  const score = points[i%8], grade = expected[i%8];
  if(score==null) return {overall:{score,reason:'paused'},network:{score,reason:'paused'}};
  const newMachine = i%8===6;
  const noRank = i%8===3;
  const rank = noRank ? 0 : i%8+1-(i%8>3?1:0);
  const value = noRank ? null : 100*(6-rank)/5;
  const network = newMachine ? {score:null,reason:'no_card_lines'} : {score,grade,parts:[
    part('availability',score,30),part('latency',score,25),part('stability',score,20),
    part('evening',score,15),part('alerts',score,10),
  ]};
  return {network,overall:{score,grade,parts:[
    part('network',network.score,50,network.reason),part('uptime',score,30),part('resources',score,20),
  ]},online_percent:95+score/20,value_rank:rank,value_count:noRank?0:6,value_reason:noRank?'once':undefined,
    value_score:value,high_value:value>=80&&score>=65};
};

async function scoreFleet(n){
  const fixture = await start({n,handle({url,json}){
    if(url.pathname==='/api/v1/web/scores'){
      json({computed_at:now,server_now:now,items:Object.fromEntries(Array.from({length:n},(_,i)=>[ID(i),fixtureScore(i)]))});
      return true;
    }
    if(url.pathname==='/api/v1/web/network-quality/fleet'){
      const id=url.searchParams.get('agent_id');
      const indices=id?[parseInt(id,16)-1]:Array.from({length:n},(_,i)=>i);
      json({start:now-day,end:now,now,machines:indices.map(i=>({
        agent_id:ID(i),name:'Synthetic-'+String(i+1).padStart(3,'0'),country_code:'HK',
        status:'online',last_seen:now,slow_threshold_ms:500,alerts_30d:0,current_alerts:0,
        objects:[],lines:[],
      }))});
      return true;
    }
    if(url.pathname.endsWith('/network-quality/alerts')){
      json([]);return true;
    }
    return false;
  }});
  for(const [i,row] of fixture.state.items.entries()){
    row.name='Synthetic-'+String(i+1).padStart(3,'0');
    row.online=i%8!==7;
    row.disabled_at=i%8===7?now-1000:null;
    row.group_id=null;
  }
  return fixture;
}

const captureDir = process.env.S3C_SCREENSHOTS;
const baselineDir = process.env.S3C_BASELINE_STATIC;
const s1Screens = process.env.V141_S1_SCREENSHOTS;
const v170Screens = process.env.V170_GM_S1_SCREENS;
async function captureV170(page, name, options = {}) {
  if (!v170Screens) return;
  fs.mkdirSync(v170Screens, {recursive: true});
  await page.evaluate(() => document.fonts.ready);
  await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
  await page.screenshot({path: path.join(v170Screens, name + '.png'), animations: 'disabled', ...options});
}
async function captureTooltip(tooltip, name) {
  if (!s1Screens) return;
  fs.mkdirSync(s1Screens, {recursive:true});
  await tooltip.page().evaluate(() => document.fonts.ready);
  await tooltip.screenshot({path:path.join(s1Screens, name+'.png'), animations:'disabled'});
}
async function capture(page,name,options={}){
  if(!captureDir)return;
  fs.mkdirSync(captureDir,{recursive:true});
  await page.evaluate(()=>document.fonts.ready);
  await page.screenshot({path:path.join(captureDir,name+'.png'),animations:'disabled',...options});
}

async function open(browser,fixture,{theme='dark',phone=false,baseline=false}={}){
  const context = await browser.newContext({
    viewport:{width:phone?390:1600,height:phone?844:1070},hasTouch:phone,isMobile:phone,
    locale:'zh-CN',
  });
  await context.route('**/*',async route=>{
    const url=new URL(route.request().url());
    if(url.origin!==fixture.base) return route.abort();
    if(baseline&&!url.pathname.startsWith('/api/')){
      const file=path.resolve(baselineDir,'.'+(url.pathname==='/'?'/index.html':url.pathname));
      if(file.startsWith(path.resolve(baselineDir)+path.sep)&&fs.existsSync(file)) return route.fulfill({path:file});
    }
    return route.continue();
  });
  // Score stamps sit on the full card, which a phone shows when chosen.
  if(phone)await context.addInitScript(()=>localStorage.setItem('404-probe.dashboard.v1',JSON.stringify({version:1,viewMode:'cards'})));
  const page=await context.newPage();
  page.setDefaultTimeout(20000);
  const errors = [];
  page.on('pageerror',error=>errors.push(error.message));
  await page.goto(fixture.base);
  await page.waitForFunction(()=>typeof dashboardData!=='undefined'&&dashboardData.ready());
  await page.evaluate(theme=>window.ProbeTheme.set(theme),theme);
  return {context,page,errors};
}

test('S3-C displays all score tiers, breakdowns and touch navigation',async t=>{
  const {chromium}=require(process.env.M02_PLAYWRIGHT);
  const browser=await chromium.launch({headless:true,executablePath:process.env.M02_CHROMIUM});
  const fixture=await scoreFleet(8);
  t.after(async()=>{await browser.close();fixture.close();});
  for(const theme of ['dark','light']){
    const {page,context,errors}=await open(browser,fixture,{theme});
    try{
      const top=page.locator('.score-stamp-card[data-tier="SSS"]');
      await top.waitFor();
      await page.waitForFunction(()=>document.querySelectorAll('.score-stamp-card').length===8);
      assert.equal(await top.getAttribute('aria-label'),'综合评分 SSS 98 分，点击查看详情');
      assert(await top.evaluate(button=>{
        const card=button.closest('.agent-card').getBoundingClientRect();
        const stamp=button.getBoundingClientRect();
        return button.contains(document.elementFromPoint(card.right+16,stamp.top+stamp.height/2));
      }),'the part of the SSS stamp over the adjacent card remains clickable');
      assert.deepEqual((await page.locator('.score-stamp-card').evaluateAll(nodes=>nodes.map(node=>node.dataset.tier))).sort(),[...expected].sort());
      assert.equal(await top.locator('svg use').getAttribute('href'),'/score-stamps.svg#grade-SSS');
      await capture(page,theme+'-cards',{fullPage:true});
      await top.hover();
      const tooltip=page.locator('#device-score-tooltip');
      await tooltip.waitFor();
      assert.equal(await tooltip.getAttribute('role'),'dialog');
      assert.equal(await tooltip.getAttribute('aria-modal'),null);
      assert.equal(await top.getAttribute('aria-describedby'),null);
      assert.equal(await top.getAttribute('aria-controls'),'device-score-tooltip');
      assert.equal(await top.getAttribute('aria-expanded'),'true');
      assert.match(await tooltip.textContent(),/可用性.*晚高峰.*告警.*近 7 天在线率.*性价比 第 1 \/ 6 名.*点击查看详情/);
      assert.deepEqual(await tooltip.locator('.score-part-label').allTextContents(),['网络','在线率','资源']);
      if (theme==='light') await captureTooltip(tooltip, '01-score-ranked');
      await capture(page,theme+'-hover');
      await top.click();
      const dialog=page.locator('#device-details[open]');
      await dialog.waitFor();
      assert.match(await dialog.locator('.score-breakdown').textContent(),/综合评分 SSS.*98.*性价比 第 1 \/ 6 名/);
      await capture(page,theme+'-details');
      await page.keyboard.press('Escape');
      await dialog.waitFor({state:'hidden'});
      const excluded = page.locator('.score-stamp-card[data-tier="A"]');
      await excluded.hover();
      await tooltip.getByText('性价比 不参与排名（一次性付费）', {exact:true}).waitFor();
      if (theme==='light') await captureTooltip(tooltip, '02-score-unranked');
      await excluded.click();
      await dialog.getByText('性价比 不参与排名（一次性付费）', {exact:true}).waitFor();
      await page.keyboard.press('Escape');
      await dialog.waitFor({state:'hidden'});
      const newStamp = page.locator('.score-stamp-card[data-tier="D"]');
      await newStamp.scrollIntoViewIfNeeded();
      await page.waitForFunction(() => !document.documentElement.classList.contains('score-scrolling'));
      await page.mouse.move(0,0);
      await newStamp.hover();
      await tooltip.getByText('未计入 · 没有启用并在卡片显示的线路', {exact:true}).waitFor();
      assert.deepEqual(await tooltip.locator('.score-part-label').allTextContents(),['网络','在线率','资源']);
      if (theme==='light') await captureTooltip(tooltip, '03-score-new-no-network');
      await page.locator('[data-view=list]').click();
      const listStamp=page.locator('.score-stamp-list[data-tier="SSS"]');
      await listStamp.waitFor();
      await page.waitForFunction(()=>document.querySelectorAll('.score-stamp-list').length===8);
      await capture(page,theme+'-list');
      await listStamp.click();
      await dialog.waitFor();
      await page.keyboard.press('Escape');
      await dialog.waitFor({state:'hidden'});
      await page.locator('.banner-name').first().click();
      await dialog.waitFor();
      await page.keyboard.press('Escape');
      await dialog.waitFor({state:'hidden'});
      await page.locator('#dashboard-network').click();
      await page.locator('.net-fleet tbody tr').first().click();
      const rating=page.locator('.score-network-badge');
      await rating.waitFor();
      assert.match(await rating.textContent(),/SSS.*98/);
      await rating.hover();
      await tooltip.waitFor();
      assert.match(await tooltip.textContent(),/网络评分 SSS.*可用性.*稳定性.*告警/);
      await capture(page,theme+'-network');
      assert.deepEqual(errors,[]);
    }finally{await context.close();}

    const mobile=await open(browser,fixture,{theme,phone:true});
    try{
      const top=mobile.page.locator('.score-stamp-card[data-tier="SSS"]');
      await top.waitFor();
      await mobile.page.emulateMedia({reducedMotion:'reduce'});
      assert.equal(await top.locator('svg').evaluate(node=>getComputedStyle(node).animationName),'none');
      assert(await top.locator('xpath=ancestor::*[contains(@class,"agent-card")]').locator('.c7-flip').evaluate(button=>{
        const r=button.getBoundingClientRect();
        return button.contains(document.elementFromPoint(r.x+r.width/2,r.y+r.height/2));
      }),'the card flip stays clickable on phones');
      const mobileLayout=await mobile.page.evaluate(()=>({
        width:document.documentElement.scrollWidth,
        overflow:[...document.querySelectorAll('body *')].flatMap(node=>{
          const right=node.getBoundingClientRect().right;
          return right>392?[[node.getAttribute('class'),Math.round(right)]]:[];
        }).slice(0,10),
      }));
      assert.equal(mobileLayout.width,390,JSON.stringify(mobileLayout.overflow));
      await capture(mobile.page,theme+'-390-cards');
      await top.tap();
      assert.equal(await mobile.page.locator('#device-score-tooltip:visible').count(),0);
      await mobile.page.locator('#device-details[open] .score-breakdown').waitFor();
      await capture(mobile.page,theme+'-390-details');
      assert.deepEqual(mobile.errors,[]);
    }finally{await mobile.context.close();}
  }
});

test('v1.7.0 score popup supports hover stay, 200ms close delay, clickable detail button, keyboard Tab/Esc, and card/list views', async t => {
  const {chromium} = require(process.env.M02_PLAYWRIGHT);
  const browser = await chromium.launch({headless: true, executablePath: process.env.M02_CHROMIUM});
  const fixture = await scoreFleet(8);
  t.after(async () => { await browser.close(); fixture.close(); });

  async function verifyInteractivePopup(page, {view, theme, firstStampSel, secondStampSel, secondHeading, expectedFirstName}) {
    const popup = page.locator('#device-score-tooltip');
    const detailDialog = page.locator('#device-details[open]');
    const firstStamp = page.locator(firstStampSel);
    const secondStamp = page.locator(secondStampSel);
    const linkBtn = popup.locator('button.score-tip-link');

    await firstStamp.waitFor();
    await secondStamp.waitFor();
    await firstStamp.scrollIntoViewIfNeeded();
    await page.waitForTimeout(160);
    await page.waitForFunction(() => !document.documentElement.classList.contains('score-scrolling'));

    // 1. Move mouse from stamp across the gap into popup -> popup stays open
    const stampBox = await firstStamp.boundingBox();
    await page.mouse.move(stampBox.x + stampBox.width / 2, stampBox.y + stampBox.height / 2);
    await popup.waitFor({state: 'visible'});
    assert.equal(await popup.getAttribute('role'), 'dialog');
    assert.equal(await firstStamp.getAttribute('aria-describedby'), null);
    assert.equal(await firstStamp.getAttribute('aria-haspopup'), 'dialog');
    assert.equal(await firstStamp.getAttribute('aria-controls'), 'device-score-tooltip');
    assert.equal(await firstStamp.getAttribute('aria-expanded'), 'true');
    assert.equal(await page.getByRole('dialog', {name: '综合评分 SSS', exact: true}).count(), 1);
    assert.equal(await linkBtn.count(), 1);
    assert.equal((await linkBtn.textContent()).trim(), '点击查看详情');

    const tipBox = await popup.boundingBox();
    if (view === 'list') {
      const {anchor, tip, badges, viewportHeight} = await popup.evaluate((el, anchorSelector) => ({
        anchor: document.querySelector(anchorSelector).getBoundingClientRect().toJSON(),
        tip: el.getBoundingClientRect().toJSON(),
        badges: [...document.querySelectorAll(`.score-stamp-list:not(${anchorSelector})`)]
          .map(badge => badge.getBoundingClientRect().toJSON()),
        viewportHeight: innerHeight,
      }), firstStampSel);
      for (const badge of badges) {
        const overlaps = tip.left < badge.right && tip.right > badge.left && tip.top < badge.bottom && tip.bottom > badge.top;
        assert.equal(overlaps, false, 'list popup must leave every other badge in its column unobstructed');
      }
      assert.equal(anchor.left - tip.right, 6, 'list popup must be 6px to the left of its badge');
      const centeredTop = anchor.top + (anchor.height - tip.height) / 2;
      const expectedTop = Math.max(8, Math.min(centeredTop, viewportHeight - tip.height - 8));
      assert.ok(Math.abs(tip.top - expectedTop) < 1, 'list popup must be vertically centered or clamped');
    }
    // Move through the 6px gap in multiple steps onto the popup body
    await page.mouse.move(tipBox.x + tipBox.width / 2, tipBox.y + tipBox.height / 2, {steps: 6});
    await page.waitForTimeout(300);
    assert.equal(await popup.isVisible(), true, `${view} (${theme}): popup must stay open when pointer moves across gap onto popup`);

    if (view === 'card') {
      // Hover the link slightly to show pointer on popup clearly for screenshot
      const linkBox = await linkBtn.boundingBox();
      await page.mouse.move(linkBox.x + linkBox.width / 2, linkBox.y + linkBox.height / 2);
      await captureV170(page, `${theme}-02-score-tooltip-hover`);
    } else {
      await captureV170(page, `review-${theme}-list-score-tooltip-hover`);
    }

    // 2. Leave popup and return within 150ms -> close cancelled, popup stays open
    await page.mouse.move(4, 4);
    await page.waitForTimeout(100);
    assert.equal(await popup.isVisible(), true, `${view} (${theme}): popup must still be open 100ms after leaving`);
    await page.mouse.move(tipBox.x + tipBox.width / 2, tipBox.y + tipBox.height / 2);
    await page.waitForTimeout(280);
    assert.equal(await popup.isVisible(), true, `${view} (${theme}): returning to popup within 150ms must cancel close`);

    // 3. Leave popup and return to stamp within 150ms -> close cancelled, popup stays open
    await page.mouse.move(4, 4);
    await page.waitForTimeout(100);
    await page.mouse.move(stampBox.x + stampBox.width / 2, stampBox.y + stampBox.height / 2);
    await page.waitForTimeout(280);
    assert.equal(await popup.isVisible(), true, `${view} (${theme}): returning to badge within 150ms must cancel close`);

    // 4. Move to another stamp -> immediately switches popup content
    const secondBox = await secondStamp.boundingBox();
    let secondX = secondBox.x + secondBox.width / 2;
    if (view === 'list') {
      secondX = stampBox.x + stampBox.width / 2;
      assert.ok(secondX > secondBox.x && secondX < secondBox.x + secondBox.width, 'adjacent list badges must share a vertical mouse path');
      const rowIds = await page.locator('.score-stamp-list').evaluateAll(nodes => nodes.slice(0, 2).map(node => node.dataset.tier));
      assert.deepEqual(rowIds, ['SSS', 'SS'], 'the test must move directly from the first list row to the second');
    }
    await page.mouse.move(secondX, secondBox.y + secondBox.height / 2, {steps: 5});
    assert.equal(await popup.getByText(secondHeading, {exact: true}).isVisible(), true, 'moving to the next badge must switch the popup immediately');
    assert.equal(await firstStamp.getAttribute('aria-expanded'), 'false');
    assert.equal(await secondStamp.getAttribute('aria-expanded'), 'true');

    // 5. Leave stamp and stay away -> closes after ~200ms
    await page.mouse.move(4, 4);
    await page.waitForTimeout(80);
    assert.equal(await popup.isVisible(), true, `${view} (${theme}): popup should not close immediately on leave`);
    await page.waitForTimeout(220);
    assert.equal(await popup.isVisible(), false, `${view} (${theme}): popup must close after ~200ms`);
    assert.equal(await secondStamp.getAttribute('aria-expanded'), 'false');
    assert.equal(await secondStamp.getAttribute('aria-controls'), null);

    // 6. Click "点击查看详情" button -> opens that device's details and closes popup
    await page.mouse.move(stampBox.x + stampBox.width / 2, stampBox.y + stampBox.height / 2);
    await popup.waitFor({state: 'visible'});
    await linkBtn.click();
    await detailDialog.waitFor({state: 'visible'});
    assert.equal(await popup.isVisible(), false, `${view} (${theme}): popup must close when opening details`);
    assert.match(await detailDialog.textContent(), new RegExp(expectedFirstName));
    assert.match(await detailDialog.locator('.score-breakdown').textContent(), /综合评分 SSS.*98/);
    await page.keyboard.press('Escape');
    await detailDialog.waitFor({state: 'hidden'});

    async function focusStampViaTab() {
      const focusedPrev = await firstStamp.evaluate(target => {
        const selector = 'a[href],button:not([disabled]),input:not([disabled]):not([type="hidden"]),select:not([disabled]),textarea:not([disabled]),[tabindex]:not([tabindex="-1"])';
        const list = [...document.querySelectorAll(selector)].filter(el => {
          if (el === target) return true;
          if (el.closest('#device-score-tooltip,[hidden],[inert]')) return false;
          const style = getComputedStyle(el);
          if (style.visibility === 'hidden' || style.display === 'none') return false;
          return el.getClientRects().length > 0;
        });
        const idx = list.indexOf(target);
        if (idx <= 0) return false;
        list[idx - 1].focus();
        return true;
      });
      assert.equal(focusedPrev, true, `${view} (${theme}): expected a tabbable element before stamp`);
      await page.keyboard.press('Tab');
      const onStamp = await firstStamp.evaluate(el => document.activeElement === el && el.matches(':focus-visible'));
      assert.equal(onStamp, true, `${view} (${theme}): Tab must land on stamp with :focus-visible`);
    }

    // 7. Keyboard navigation: Tab to badge -> popup opens -> Tab to link -> Enter opens details
    await page.mouse.move(4, 4);
    await page.waitForTimeout(260);
    await focusStampViaTab();
    await popup.waitFor({state: 'visible'});

    // Press Tab -> focus moves into "点击查看详情" button
    await page.keyboard.press('Tab');
    const focusedLink = await page.evaluate(() => ({
      isLink: document.activeElement?.classList?.contains('score-tip-link') === true,
      focusVisible: document.activeElement?.matches?.(':focus-visible') === true,
    }));
    assert.deepEqual(focusedLink, {isLink: true, focusVisible: true}, `${view} (${theme}): Tab from stamp must focus link button`);

    if (view === 'card') {
      await captureV170(page, `${theme}-03-score-link-focus`);
    }

    // Press Enter on link -> opens device details and closes popup
    await page.keyboard.press('Enter');
    await detailDialog.waitFor({state: 'visible'});
    assert.equal(await popup.isVisible(), false, `${view} (${theme}): Enter on link must close popup`);
    assert.match(await detailDialog.textContent(), new RegExp(expectedFirstName));
    await page.keyboard.press('Escape');
    await detailDialog.waitFor({state: 'hidden'});

    // 8. Esc from link closes popup and restores focus to badge without reopening popup
    await focusStampViaTab();
    await popup.waitFor({state: 'visible'});
    await page.keyboard.press('Tab');
    assert.equal(await page.evaluate(() => document.activeElement?.classList?.contains('score-tip-link')), true);
    await page.keyboard.press('Escape');
    await popup.waitFor({state: 'hidden'});
    const restoredToStamp = await firstStamp.evaluate(el => document.activeElement === el);
    assert.equal(restoredToStamp, true, `${view} (${theme}): Esc must return focus to badge`);
    await page.waitForTimeout(100);
    assert.equal(await popup.isVisible(), false, `${view} (${theme}): popup must stay closed after Esc returns focus`);

    // 9. Focus leaving badge & popup via Tab closes popup
    await focusStampViaTab();
    await popup.waitFor({state: 'visible'});
    await page.keyboard.press('Tab'); // to link
    assert.equal(await page.evaluate(() => document.activeElement?.classList?.contains('score-tip-link')), true);
    await page.keyboard.press('Tab'); // out of popup
    await popup.waitFor({state: 'hidden'});
    const focusOutside = await page.evaluate(() => {
      const tip = document.querySelector('#device-score-tooltip');
      return !tip?.contains(document.activeElement);
    });
    assert.equal(focusOutside, true, `${view} (${theme}): Tab out of link must move focus outside popup and close it`);
  }

  for (const theme of ['dark', 'light']) {
    const {page, context, errors} = await open(browser, fixture, {theme});
    try {
      await verifyInteractivePopup(page, {
        view: 'card',
        theme,
        firstStampSel: '.score-stamp-card[data-tier="SSS"]',
        secondStampSel: '.score-stamp-card[data-tier="SS"]',
        secondHeading: '综合评分 SS',
        expectedFirstName: 'Synthetic-001',
      });

      await page.locator('[data-view=list]').click();
      await verifyInteractivePopup(page, {
        view: 'list',
        theme,
        firstStampSel: '.score-stamp-list[data-tier="SSS"]',
        secondStampSel: '.score-stamp-list[data-tier="SS"]',
        secondHeading: '综合评分 SS',
        expectedFirstName: 'Synthetic-001',
      });

      assert.deepEqual(errors, []);
    } finally {
      await context.close();
    }
  }
});

test('switching views closes a score popup while the pointer stays on it', async t => {
  const {chromium} = require(process.env.M02_PLAYWRIGHT);
  const browser = await chromium.launch({headless: true, executablePath: process.env.M02_CHROMIUM});
  const fixture = await scoreFleet(8);
  t.after(async () => { await browser.close(); fixture.close(); });
  const {page, errors} = await open(browser, fixture);
  const popup = page.locator('#device-score-tooltip');
  const badges = {
    cards: page.locator('.score-stamp-card[data-tier="SSS"]'),
    list: page.locator('.score-stamp-list[data-tier="SSS"]'),
  };

  for (let repeat = 0; repeat < 3; repeat++) {
    for (const [from, to] of [['cards', 'list'], ['list', 'cards']]) {
      const switchView = page.locator(`[data-view=${to}]`);
      await switchView.focus();
      await badges[from].scrollIntoViewIfNeeded();
      await page.waitForTimeout(160);
      await page.waitForFunction(() => !document.documentElement.classList.contains('score-scrolling'));
      await badges[from].hover();
      await popup.hover();
      await page.keyboard.press('Space');
      await badges[to].waitFor();
      assert.equal(await popup.isVisible(), false, `switching from ${from} to ${to} must dismiss its score popup`);
    }
  }
  assert.deepEqual(errors, []);
});

test('list popup fits the viewport edges, falls back below, and keeps its close delay during a score refresh', async t => {
  const {chromium} = require(process.env.M02_PLAYWRIGHT);
  const browser = await chromium.launch({headless: true, executablePath: process.env.M02_CHROMIUM});
  const fixture = await scoreFleet(8);
  t.after(async () => { await browser.close(); fixture.close(); });
  const {page, errors} = await open(browser, fixture);
  await page.locator('.score-stamp-card[data-tier="SSS"]').waitFor();
  await page.evaluate(id => {
    const model = DeviceScores.forAgent({agent_id: id});
    const stamp = DeviceScores.stamp(document, 'list', () => {});
    stamp.update(model);
    stamp.button.id = 'edge-case-score-badge';
    Object.assign(stamp.slot.style, {position: 'fixed', zIndex: '10001'});
    document.body.append(stamp.slot);
    stamp.button.refreshScore = () => stamp.update({...model});
  }, ID(0));

  const stamp = page.locator('#edge-case-score-badge');
  const popup = page.locator('#device-score-tooltip');
  const {height} = page.viewportSize();
  async function openAt(left, top) {
    await page.mouse.move(4, 4);
    await popup.waitFor({state: 'hidden'});
    await stamp.evaluate((button, coords) => Object.assign(button.parentElement.style, coords), {left: left + 'px', top: top + 'px'});
    await stamp.hover();
    await popup.waitFor({state: 'visible'});
    return {anchor: await stamp.boundingBox(), tip: await popup.boundingBox()};
  }

  const topEdge = await openAt(1000, 8);
  assert.equal(topEdge.tip.y, 8);
  const bottomEdge = await openAt(1000, height - 44);
  assert.ok(Math.abs(bottomEdge.tip.y + bottomEdge.tip.height - (height - 8)) < 1);

  const fallback = await openAt(240, 220);
  assert.equal(fallback.tip.y, fallback.anchor.y + fallback.anchor.height + 6);
  await page.mouse.move(4, 4);
  assert.equal(await popup.isVisible(), true);
  await stamp.evaluate(button => button.refreshScore());
  await popup.waitFor({state: 'hidden', timeout: 1000});

  const fallbackAbove = await openAt(240, height - 44);
  assert.equal(fallbackAbove.tip.y + fallbackAbove.tip.height, fallbackAbove.anchor.y - 6);

  await page.setViewportSize({width: 1600, height: 180});
  const shortViewport = await openAt(1000, 24);
  assert.equal(shortViewport.tip.y, 8);
  assert.ok(shortViewport.tip.y + shortViewport.tip.height <= 172);
  assert.equal(await popup.evaluate(el => el.scrollHeight > el.clientHeight), true);
  await popup.evaluate(el => new Promise(resolve => {
    el.addEventListener('scroll', resolve, {once: true});
    el.scrollTop = 32;
  }));
  assert.equal(await popup.isVisible(), true);
  assert.deepEqual(errors, []);
});

test('S3-C compares 200-device card scrolling against S3-B',{skip:!baselineDir&&'Optional S3-B comparison assets unavailable (S3C_BASELINE_STATIC)'},async t=>{
  const {chromium}=require(process.env.M02_PLAYWRIGHT);
  const browser=await chromium.launch({headless:true,executablePath:process.env.M02_CHROMIUM});
  const fixture=await scoreFleet(200);
  t.after(async()=>{await browser.close();fixture.close();});
  for(const baseline of [true,false]){
    const {page,context,errors}=await open(browser,fixture,{baseline});
    try{
      await page.waitForFunction(()=>document.querySelectorAll('.agent-card').length===200);
      if(!baseline)await page.locator('.score-stamp-card[data-tier="SSS"]').first().waitFor();
      const result=await page.evaluate(async()=>{
        const range=document.documentElement.scrollHeight-innerHeight;
        const frames=[];
        const frame=()=>new Promise(resolve=>requestAnimationFrame(resolve));
        for(let repeat=0;repeat<3;repeat++){
          window.scrollTo(0,0);await frame();let previous=await frame();
          for(let i=0;i<120;i++){
            window.scrollTo(0,range*(i<60?i:120-i)/60);
            const next=await frame();
            frames.push(next-previous);previous=next;
          }
        }
        frames.sort((a,b)=>a-b);
        return {frames:frames.length,median:frames[Math.floor(frames.length*.5)],
          p95:frames[Math.floor(frames.length*.95)],over32:frames.filter(value=>value>32).length};
      });
      t.diagnostic((baseline?'S3-B':'S3-C')+' '+JSON.stringify(result));
      assert.deepEqual(errors,[]);
    }finally{await context.close();}
  }
});
