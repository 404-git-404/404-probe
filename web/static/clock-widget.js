/* Left-panel world clock + weather widget and Settings -> Clock controller. */
(function(root){
  'use strict';
  const SVG_NS = 'http://www.w3.org/2000/svg';
  const CLOCK_COLLAPSED_KEY = 'probe.panelClock.collapsed';
  const MAX_CITIES = 6;
  const DEFAULT_WEATHER_REFRESH_MS = 10 * 60 * 1000;
  const DEFAULT_SEARCH_DEBOUNCE_MS = 400;
  const DEFAULT_RATE_LIMIT_RETRY_MS = 1100;

  function describeWeatherCode(code){
    if(typeof code !== 'number' || !Number.isInteger(code)) return {text: '未知', icon: 'unknown'};
    if(code === 0) return {text: '晴', icon: 'sun'};
    if(code === 1) return {text: '大致晴', icon: 'sun'};
    if(code === 2) return {text: '多云', icon: 'partly-cloudy'};
    if(code === 3) return {text: '阴', icon: 'cloudy'};
    if(code === 45 || code === 48) return {text: '雾', icon: 'fog'};
    if(code >= 51 && code <= 57) return {text: '毛毛雨', icon: 'rain'};
    if(code >= 61 && code <= 67) return {text: '雨', icon: 'rain'};
    if(code >= 71 && code <= 77) return {text: '雪', icon: 'snow'};
    if(code >= 80 && code <= 82) return {text: '阵雨', icon: 'rain'};
    if(code === 85 || code === 86) return {text: '阵雪', icon: 'snow'};
    if(code >= 95 && code <= 99) return {text: '雷雨', icon: 'thunder'};
    return {text: '未知', icon: 'unknown'};
  }

  const WEATHER_PATHS = {
    sun: [
      ['circle', {cx: 8, cy: 8, r: 3}],
      ['path', {d: 'M8 1.5v1.6M8 12.9v1.6M1.5 8h1.6M12.9 8h1.6M3.4 3.4l1.1 1.1M11.5 11.5l1.1 1.1M12.6 3.4l-1.1 1.1M4.5 11.5l-1.1 1.1'}],
    ],
    'partly-cloudy': [
      ['path', {d: 'M6 5.5a2.3 2.3 0 1 1 3.5-1.9'}],
      ['path', {d: 'M6 1.6v1.1M2.7 3.1l.8.8M1.7 6.3h1.1'}],
      ['path', {d: 'M5.5 13h6.3a2.4 2.4 0 0 0 .2-4.8A3.3 3.3 0 0 0 5.6 7.5a2.6 2.6 0 0 0-.1 5.5z'}],
    ],
    cloudy: [
      ['path', {d: 'M4.8 12.6h6.9a2.5 2.5 0 0 0 .2-5A3.6 3.6 0 0 0 5 6.8a2.9 2.9 0 0 0-.2 5.8z'}],
    ],
    fog: [
      ['path', {d: 'M4.5 8.5h7a2.2 2.2 0 0 0 .1-4.4 3.2 3.2 0 0 0-6.1-.8A2.5 2.5 0 0 0 4.5 8.5z'}],
      ['path', {d: 'M2.5 11h11M4 13.5h8'}],
    ],
    rain: [
      ['path', {d: 'M4.5 9.2h7a2.2 2.2 0 0 0 .2-4.4 3.2 3.2 0 0 0-6.2-.8 2.6 2.6 0 0 0-1 5.2z'}],
      ['path', {d: 'M5.5 11.6l-.9 2.3M8.5 11.6l-.9 2.3M11.5 11.6l-.9 2.3'}],
    ],
    snow: [
      ['path', {d: 'M4.5 9.2h7a2.2 2.2 0 0 0 .2-4.4 3.2 3.2 0 0 0-6.2-.8 2.6 2.6 0 0 0-1 5.2z'}],
      ['circle', {cx: 5.2, cy: 12.6, r: 0.7, fill: 'currentColor', stroke: 'none'}],
      ['circle', {cx: 8.2, cy: 13.2, r: 0.7, fill: 'currentColor', stroke: 'none'}],
      ['circle', {cx: 11.2, cy: 12.6, r: 0.7, fill: 'currentColor', stroke: 'none'}],
    ],
    thunder: [
      ['path', {d: 'M4.5 9h7a2.2 2.2 0 0 0 .2-4.4 3.2 3.2 0 0 0-6.2-.8A2.6 2.6 0 0 0 4.5 9z'}],
      ['path', {d: 'M8.8 9.4l-1.8 2.8h2l-1.4 2.5'}],
    ],
    unknown: [
      ['circle', {cx: 8, cy: 8, r: 5.5}],
      ['path', {d: 'M6.4 6.5a1.7 1.7 0 0 1 3.2.8c0 1.1-1.6 1.4-1.6 2.3'}],
      ['circle', {cx: 8, cy: 11.5, r: 0.6, fill: 'currentColor', stroke: 'none'}],
    ],
  };

  function createWeatherIcon(doc, iconKey){
    const key = Object.hasOwn(WEATHER_PATHS, iconKey) ? iconKey : 'unknown';
    const svg = doc.createElementNS(SVG_NS, 'svg');
    svg.setAttribute('class', 'clock-weather-icon');
    svg.setAttribute('viewBox', '0 0 16 16');
    svg.setAttribute('width', '13');
    svg.setAttribute('height', '13');
    svg.setAttribute('fill', 'none');
    svg.setAttribute('stroke', 'currentColor');
    svg.setAttribute('stroke-width', '1.35');
    svg.setAttribute('stroke-linecap', 'round');
    svg.setAttribute('stroke-linejoin', 'round');
    svg.setAttribute('aria-hidden', 'true');
    svg.dataset.weatherIcon = key;
    for(const [tag, attrs] of WEATHER_PATHS[key]){
      const node = doc.createElementNS(SVG_NS, tag);
      for(const [k, v] of Object.entries(attrs)) node.setAttribute(k, String(v));
      svg.append(node);
    }
    return svg;
  }

  const formatterCache = new Map();
  function getTimeFormatter(timezone){
    if(typeof timezone !== 'string' || !timezone) return null;
    if(formatterCache.has(timezone)) return formatterCache.get(timezone);
    try{
      const fmt = new Intl.DateTimeFormat('en-GB', {
        timeZone: timezone,
        hour: '2-digit',
        minute: '2-digit',
        second: '2-digit',
        hour12: false,
        hourCycle: 'h23',
      });
      formatterCache.set(timezone, fmt);
      return fmt;
    }catch{
      formatterCache.set(timezone, null);
      return null;
    }
  }

  function formatCityTime(date, timezone){
    const fmt = getTimeFormatter(timezone);
    if(!fmt) return '--:--:--';
    try{
      const formatted = fmt.format(date instanceof Date ? date : new Date(date));
      return formatted.replace(/^24:/, '00:');
    }catch{
      return '--:--:--';
    }
  }

  function formatTemperature(tempC){
    if(typeof tempC !== 'number' || !Number.isFinite(tempC)) return '';
    const rounded = Math.round(tempC);
    return `${rounded === 0 ? 0 : rounded}°C`;
  }

  function formatSearchResult(item){
    if(!item || typeof item !== 'object') return '';
    return [item.name, item.admin1, item.country].filter(v => typeof v === 'string' && v.trim()).join(' · ');
  }

  function readCollapsed(storage){
    try{ return Boolean(storage && storage.getItem(CLOCK_COLLAPSED_KEY) === '1'); }catch{ return false; }
  }
  function writeCollapsed(storage, collapsed){
    try{ if(storage) storage.setItem(CLOCK_COLLAPSED_KEY, collapsed ? '1' : '0'); }catch{}
  }

  function createPanelClock({
    doc = root.document,
    host = doc.getElementById('panel-clock'),
    fetcher = (...args) => root.fetch(...args),
    unauthorized = () => {},
    storage = null,
    now = () => Date.now(),
    displayNow = now,
    onCities = () => {},
    refreshMs = DEFAULT_WEATHER_REFRESH_MS,
  } = {}){
    const getStorage = () => {
      if(storage !== null) return storage;
      try{ return root.localStorage; }catch{ return null; }
    };
    const listEl = host?.querySelector('#clock-list') || doc.getElementById('clock-list');
    const toggleBtn = host?.querySelector('#clock-toggle') || doc.getElementById('clock-toggle');
    let cities = [];
    let collapsed = readCollapsed(getStorage());
    let tickTimer = null, refreshTimer = null, followUpTimer = null, fetchController = null, closed = false;
    let timeEls = [];
    let nextWeatherAt = 0;

    function syncCollapseUI(){
      if(!host) return;
      host.dataset.collapsed = String(collapsed);
      if(toggleBtn){
        toggleBtn.setAttribute('aria-expanded', String(!collapsed));
        const label = collapsed ? '展开时钟' : '折叠时钟';
        toggleBtn.setAttribute('aria-label', label);
        toggleBtn.title = label;
        toggleBtn.textContent = collapsed ? '⌃' : '⌄';
      }
    }

    function updateTimes(){
      if(!timeEls.length) return;
      const d = new Date(displayNow());
      for(const {el, timezone} of timeEls){
        const val = formatCityTime(d, timezone);
        if(el.textContent !== val) el.textContent = val;
      }
    }

    function stopTick(){
      if(tickTimer !== null){ clearInterval(tickTimer); tickTimer = null; }
    }
    function startTick(){
      stopTick();
      if(closed || !cities.length || doc.hidden) return;
      tickTimer = setInterval(updateTimes, 1000);
    }

    function render(){
      if(!host || !listEl) return;
      syncCollapseUI();
      if(!cities.length){
        host.hidden = true;
        listEl.replaceChildren();
        timeEls = [];
        stopTick();
        return;
      }
      host.hidden = false;
      const visible = collapsed ? cities.slice(0, 1) : cities.slice(0, MAX_CITIES);
      const frag = doc.createDocumentFragment();
      const nextTimeEls = [];
      const d = new Date(displayNow());
      for(const city of visible){
        const row = doc.createElement('div');
        row.className = 'clock-row';
        row.dataset.cityName = city.name || '';
        row.dataset.timezone = city.timezone || '';

        const nameEl = doc.createElement('span');
        nameEl.className = 'clock-city';
        nameEl.textContent = city.name || '';
        nameEl.title = [city.name, city.country].filter(Boolean).join(' · ');

        const timeEl = doc.createElement('span');
        timeEl.className = 'clock-time';
        timeEl.textContent = formatCityTime(d, city.timezone);
        nextTimeEls.push({el: timeEl, timezone: city.timezone});

        row.append(nameEl, timeEl);

        if(city.weather && typeof city.weather === 'object'){
          const info = describeWeatherCode(city.weather.weather_code);
          const weatherEl = doc.createElement('span');
          weatherEl.className = 'clock-weather';
          weatherEl.dataset.weatherCode = String(city.weather.weather_code ?? '');

          const tempStr = formatTemperature(city.weather.temperature_c);
          if(tempStr){
            const tempEl = doc.createElement('span');
            tempEl.className = 'clock-temp';
            tempEl.textContent = tempStr;
            weatherEl.append(tempEl);
          }
          weatherEl.append(createWeatherIcon(doc, info.icon));
          const textEl = doc.createElement('span');
          textEl.className = 'clock-weather-text';
          textEl.textContent = info.text;
          weatherEl.append(textEl);
          row.append(weatherEl);
        }
        frag.append(row);
      }
      listEl.replaceChildren(frag);
      timeEls = nextTimeEls;
      startTick();
    }

    function setCities(next){
      cities = Array.isArray(next) ? next.slice(0, MAX_CITIES) : [];
      onCities(cities);
      render();
    }

    async function refresh(){
      if(closed || doc.hidden) return;
      nextWeatherAt = now() + refreshMs;
      fetchController?.abort();
      const controller = new AbortController();
      fetchController = controller;
      try{
        const res = await fetcher('/api/v1/web/clock', {cache: 'no-store', signal: controller.signal});
        if(closed || controller !== fetchController || controller.signal.aborted) return;
        if(res.status === 401){ unauthorized(); return; }
        if(!res.ok) return;
        const body = await res.json().catch(() => null);
        if(closed || controller !== fetchController || controller.signal.aborted) return;
        if(body && Array.isArray(body.cities)) setCities(body.cities);
      }catch{}
    }

    toggleBtn?.addEventListener('click', () => {
      collapsed = !collapsed;
      writeCollapsed(getStorage(), collapsed);
      render();
    });

    function stopWeather(){
      clearTimeout(refreshTimer); refreshTimer = null;
      clearTimeout(followUpTimer); followUpTimer = null;
      fetchController?.abort(); fetchController = null;
    }

    function scheduleWeather(){
      clearTimeout(refreshTimer);
      refreshTimer = setTimeout(() => {
        if(closed || doc.hidden) return;
        void refresh();
        scheduleWeather();
      }, Math.max(0, nextWeatherAt - now()));
    }

    const onVisibility = () => {
      if(doc.hidden){
        stopTick();
        stopWeather();
      }else if(!closed){
        updateTimes();
        startTick();
        if(now() >= nextWeatherAt) void refresh();
        scheduleWeather();
      }
    };
    const onClockUpdated = event => {
      if(Array.isArray(event.detail?.cities)){
        setCities(event.detail.cities);
        clearTimeout(followUpTimer);
        if(!closed && !doc.hidden && event.detail.cities.some(c => !c?.weather)){
          followUpTimer = setTimeout(() => { void refresh(); scheduleWeather(); }, 3000);
        }
      }
    };
    doc.addEventListener('visibilitychange', onVisibility);
    doc.addEventListener('404-probe:clock-updated', onClockUpdated);

    syncCollapseUI();
    onVisibility();

    return {
      refresh,
      setCities,
      updateTimes,
      cities: () => cities.slice(),
      collapsed: () => collapsed,
      close(){
        closed = true;
        stopTick();
        stopWeather();
        doc.removeEventListener('visibilitychange', onVisibility);
        doc.removeEventListener('404-probe:clock-updated', onClockUpdated);
      },
    };
  }

  function createClockSettings({
    doc = root.document,
    section = doc.getElementById('clock'),
    request,
    onChanged = () => {},
    searchDebounceMs = DEFAULT_SEARCH_DEBOUNCE_MS,
    rateLimitRetryMs = DEFAULT_RATE_LIMIT_RETRY_MS,
  } = {}){
    if(!section) return {load: () => Promise.resolve(), close: () => {}};
    const searchInput = section.querySelector('#clock-search');
    const searchStatus = section.querySelector('#clock-search-status');
    const searchResultsEl = section.querySelector('#clock-search-results');
    const countEl = section.querySelector('#clock-count');
    const saveStatus = section.querySelector('#clock-save-status');
    const emptyEl = section.querySelector('#clock-empty');
    const selectedListEl = section.querySelector('#clock-selected-list');

    let cities = [];
    let searchResults = [];
    let saving = false;
    let loaded = false;
    let debounceTimer = null;
    let retryTimer = null;
    let searchSeq = 0;

    function clearTimers(){
      clearTimeout(debounceTimer); debounceTimer = null;
      clearTimeout(retryTimer); retryTimer = null;
    }

    function setSearchStatus(text, isError = false){
      if(!searchStatus) return;
      searchStatus.textContent = text;
      searchStatus.hidden = !text;
      searchStatus.classList.toggle('settings-error', Boolean(isError));
    }

    function setSaveStatus(text, isError = false){
      if(!saveStatus) return;
      saveStatus.textContent = text;
      saveStatus.hidden = !text;
      saveStatus.classList.toggle('settings-error', Boolean(isError));
    }

    function renderSearchResults(){
      if(!searchResultsEl) return;
      if(!searchResults.length){
        searchResultsEl.hidden = true;
        searchResultsEl.replaceChildren();
        return;
      }
      const isFull = cities.length >= MAX_CITIES;
      const frag = doc.createDocumentFragment();
      for(let i = 0; i < searchResults.length; i++){
        const item = searchResults[i];
        const btn = doc.createElement('button');
        btn.type = 'button';
        btn.className = 'clock-search-item';
        btn.dataset.clockSearchIdx = String(i);
        btn.textContent = formatSearchResult(item);
        btn.disabled = saving || isFull;
        if(isFull){
          btn.classList.add('is-full');
          btn.title = '最多 6 个';
        }else{
          btn.title = '点击添加';
        }
        frag.append(btn);
      }
      searchResultsEl.replaceChildren(frag);
      searchResultsEl.hidden = false;
    }

    function renderSelected(){
      if(countEl) countEl.textContent = `${cities.length} / ${MAX_CITIES}`;
      if(emptyEl) emptyEl.hidden = cities.length > 0;
      if(!selectedListEl) return;
      if(!cities.length){
        selectedListEl.hidden = true;
        selectedListEl.replaceChildren();
        renderSearchResults();
        return;
      }
      const frag = doc.createDocumentFragment();
      for(let i = 0; i < cities.length; i++){
        const city = cities[i];
        const li = doc.createElement('li');
        li.className = 'clock-selected-row';
        li.dataset.clockIdx = String(i);

        const info = doc.createElement('span');
        info.className = 'clock-selected-info';
        const nameSpan = doc.createElement('strong');
        nameSpan.className = 'clock-selected-name';
        nameSpan.textContent = city.name || '';
        const countrySpan = doc.createElement('span');
        countrySpan.className = 'clock-selected-country';
        countrySpan.textContent = city.country || '';
        info.append(nameSpan, countrySpan);

        const actions = doc.createElement('span');
        actions.className = 'clock-selected-actions';

        const upBtn = doc.createElement('button');
        upBtn.type = 'button';
        upBtn.className = 'clock-row-btn';
        upBtn.dataset.clockMove = 'up';
        upBtn.dataset.clockIdx = String(i);
        upBtn.textContent = '↑';
        upBtn.setAttribute('aria-label', `上移 ${city.name || ''}`);
        upBtn.disabled = saving || i === 0;

        const downBtn = doc.createElement('button');
        downBtn.type = 'button';
        downBtn.className = 'clock-row-btn';
        downBtn.dataset.clockMove = 'down';
        downBtn.dataset.clockIdx = String(i);
        downBtn.textContent = '↓';
        downBtn.setAttribute('aria-label', `下移 ${city.name || ''}`);
        downBtn.disabled = saving || i === cities.length - 1;

        const delBtn = doc.createElement('button');
        delBtn.type = 'button';
        delBtn.className = 'clock-row-btn clock-row-del';
        delBtn.dataset.clockRemove = String(i);
        delBtn.textContent = '×';
        delBtn.setAttribute('aria-label', `删除 ${city.name || ''}`);
        delBtn.disabled = saving;

        actions.append(upBtn, downBtn, delBtn);
        li.append(info, actions);
        frag.append(li);
      }
      selectedListEl.replaceChildren(frag);
      selectedListEl.hidden = false;
      renderSearchResults();
    }

    async function saveCities(nextCities){
      if(saving) return;
      const prevCities = cities;
      const payload = {
        cities: nextCities.slice(0, MAX_CITIES).map(c => ({
          name: String(c.name || ''),
          country: String(c.country || ''),
          latitude: Number(c.latitude) || 0,
          longitude: Number(c.longitude) || 0,
          timezone: String(c.timezone || ''),
        })),
      };
      saving = true;
      cities = nextCities.slice(0, MAX_CITIES);
      setSaveStatus('');
      renderSelected();
      try{
        const res = await request('/api/v1/web/clock', 'PUT', payload);
        cities = Array.isArray(res?.cities) ? res.cities.slice(0, MAX_CITIES) : cities;
        doc.dispatchEvent(new CustomEvent('404-probe:clock-updated', {detail: {cities: cities.slice()}}));
        onChanged(cities.slice());
      }catch(error){
        cities = prevCities;
        const code = error?.details?.code || '';
        setSaveStatus(code === 'invalid_cities' ? '城市列表无效，请重试。' : (error?.details?.message || '保存失败，请重试。'), true);
      }finally{
        saving = false;
        renderSelected();
      }
    }

    async function runSearch(query, seq, allowRetry){
      if(seq !== searchSeq) return;
      setSearchStatus('搜索中…', false);
      try{
        const res = await request(`/api/v1/web/clock/search?q=${encodeURIComponent(query)}`);
        if(seq !== searchSeq) return;
        searchResults = Array.isArray(res?.results) ? res.results : [];
        if(!searchResults.length) setSearchStatus('没有找到匹配的城市', false);
        else setSearchStatus('', false);
        renderSearchResults();
      }catch(error){
        if(seq !== searchSeq) return;
        const code = error?.details?.code || '';
        if((error?.status === 429 || code === 'rate_limited') && allowRetry){
          clearTimeout(retryTimer);
          retryTimer = setTimeout(() => { void runSearch(query, seq, false); }, rateLimitRetryMs);
          return;
        }
        searchResults = [];
        renderSearchResults();
        setSearchStatus('搜索失败，稍后再试', true);
      }
    }

    searchInput?.addEventListener('input', () => {
      clearTimers();
      searchSeq++;
      const q = searchInput.value.trim();
      if(!q){
        searchResults = [];
        setSearchStatus('', false);
        renderSearchResults();
        return;
      }
      const seq = searchSeq;
      debounceTimer = setTimeout(() => { void runSearch(q, seq, true); }, searchDebounceMs);
    });

    searchResultsEl?.addEventListener('click', event => {
      const btn = event.target.closest('[data-clock-search-idx]');
      if(!btn || btn.disabled || saving || cities.length >= MAX_CITIES) return;
      const item = searchResults[Number(btn.dataset.clockSearchIdx)];
      if(!item) return;
      void saveCities([...cities, {
        name: item.name,
        country: item.country || '',
        latitude: item.latitude,
        longitude: item.longitude,
        timezone: item.timezone,
      }]);
    });

    selectedListEl?.addEventListener('click', event => {
      if(saving) return;
      const moveBtn = event.target.closest('[data-clock-move]');
      if(moveBtn){
        const idx = Number(moveBtn.dataset.clockIdx);
        const dir = moveBtn.dataset.clockMove === 'up' ? -1 : 1;
        const nextIdx = idx + dir;
        if(idx >= 0 && idx < cities.length && nextIdx >= 0 && nextIdx < cities.length){
          const next = cities.slice();
          [next[idx], next[nextIdx]] = [next[nextIdx], next[idx]];
          void saveCities(next);
        }
        return;
      }
      const delBtn = event.target.closest('[data-clock-remove]');
      if(delBtn){
        const idx = Number(delBtn.dataset.clockRemove);
        if(idx >= 0 && idx < cities.length){
          const next = cities.filter((_, i) => i !== idx);
          void saveCities(next);
        }
      }
    });

    async function load(){
      setSaveStatus('');
      try{
        const res = await request('/api/v1/web/clock');
        cities = Array.isArray(res?.cities) ? res.cities.slice(0, MAX_CITIES) : [];
        loaded = true;
        renderSelected();
        doc.dispatchEvent(new CustomEvent('404-probe:clock-updated', {detail: {cities: cities.slice()}}));
      }catch{
        if(!loaded) setSaveStatus('读取城市列表失败，请重试。', true);
      }
    }

    return {
      load,
      close(){ clearTimers(); searchSeq++; },
    };
  }

  const api = {
    createPanelClock,
    createClockSettings,
    describeWeatherCode,
    formatCityTime,
    formatTemperature,
    formatSearchResult,
    createWeatherIcon,
    CLOCK_COLLAPSED_KEY,
    MAX_CITIES,
  };
  if(typeof module === 'object' && module.exports) module.exports = api;
  else root.ClockWidget = api;
})(typeof globalThis === 'object' ? globalThis : this);
