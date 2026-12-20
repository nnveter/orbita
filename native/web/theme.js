// Runs before first paint to avoid a flash of the wrong colour scheme.
try {
  document.querySelector('meta[name="color-scheme"]').content = localStorage.getItem('color-scheme') ?? 'light dark';
} catch {}
