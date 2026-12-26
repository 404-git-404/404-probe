function readFixtureBatch(url, read) {
  if (url.pathname !== '/api/v1/web/batch') return null;
  return url.searchParams.getAll('p').map(path => {
    const body = read(new URL(path, url.origin));
    return body === undefined ? {status: 404, body: {}} : {status: 200, body};
  });
}

module.exports = {readFixtureBatch};
