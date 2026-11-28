// Light/dark switch. The mode lives in localStorage; "system" follows the OS. The class `app-dark` on <html>
// drives both PrimeVue (darkModeSelector) and Tailwind's dark: variant.
import { ref, watchEffect } from 'vue'

export type ThemeMode = 'system' | 'light' | 'dark'
const KEY = 'imgsearch-theme'

function stored(): ThemeMode {
  try {
    const v = localStorage.getItem(KEY)
    return v === 'light' || v === 'dark' ? v : 'system'
  } catch {
    return 'system'
  }
}

export const themeMode = ref<ThemeMode>(stored())
const media = window.matchMedia('(prefers-color-scheme: dark)')
const systemDark = ref(media.matches)
media.addEventListener('change', (e) => (systemDark.value = e.matches))

export const isDark = ref(false)

watchEffect(() => {
  isDark.value = themeMode.value === 'dark' || (themeMode.value === 'system' && systemDark.value)
  document.documentElement.classList.toggle('app-dark', isDark.value)
  document.querySelector('meta[name="theme-color"]')?.setAttribute('content', isDark.value ? '#0c0c0f' : '#fafafa')
  try {
    if (themeMode.value === 'system') localStorage.removeItem(KEY)
    else localStorage.setItem(KEY, themeMode.value)
  } catch {
    // Private mode / blocked storage: the choice just does not persist.
  }
})

const order: ThemeMode[] = ['system', 'light', 'dark']
export const cycleTheme = () => (themeMode.value = order[(order.indexOf(themeMode.value) + 1) % order.length]!)
export const themeLabel: Record<ThemeMode, string> = { system: 'System', light: 'Hell', dark: 'Dunkel' }
export const themeIcon: Record<ThemeMode, string> = { system: 'pi pi-desktop', light: 'pi pi-sun', dark: 'pi pi-moon' }
