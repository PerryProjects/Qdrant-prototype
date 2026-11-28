// Applies the stored theme before first paint (no light flash in dark mode). A file instead of an inline
// script because the server's CSP only allows scripts from 'self'. Keep in sync with src/theme.ts.
try {
  var t = localStorage.getItem('imgsearch-theme')
  if (t === 'dark' || (t !== 'light' && matchMedia('(prefers-color-scheme: dark)').matches))
    document.documentElement.classList.add('app-dark')
} catch (e) {}
