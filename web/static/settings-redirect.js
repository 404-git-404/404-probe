(() => {
  const section = location.hash.slice(1);
  const target = ['update', 'password', 'targets', 'regions', 'backup', 'ha', 'appearance', 'about'].includes(section) ? section : 'update';
  location.replace('/' + location.search + '#' + target);
})();
