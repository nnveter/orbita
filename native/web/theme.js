// Main translates the texts of the panel (i18n.go) and names the languages it
// has here. LOCALE writes dates and numbers as in the reader's country.
const LANGUAGES = [];
const LANG = document.documentElement.lang;
const LOCALE = LANG === 'ru' ? 'ru-RU' : navigator.languages.find((l) => l.split('-')[0] === LANG) || { en: 'en-GB' }[LANG] || LANG;

// Runs before first paint to avoid a flash of the wrong colour scheme.
try {
  document.querySelector('meta[name="color-scheme"]').content = localStorage.getItem('color-scheme') ?? 'light dark';
} catch {}
