'use strict';

window.foodNasReminders = false;

window.foodAPI = async function foodAPI(path, options = {}) {
  const route = String(path).replace(/^\//, '');
  if (!/^api\/[A-Za-z0-9/_-]+(?:\?[^#]*)?$/.test(route)) {
    throw new Error('无效的接口地址');
  }
  const url = new URL(route, location.href);
  return fetch(url, { ...options, mode: 'same-origin', credentials: 'same-origin', redirect: 'error' });
};
