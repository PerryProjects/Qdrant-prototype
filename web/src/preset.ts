// PrimeVue preset: Aura with an own primary colour ("iris") and zinc surfaces. Pure data, so vite.config.ts can
// import it to precompile the theme CSS (see primevueThemeCss there).
import { definePreset } from '@primeuix/themes'
import Aura from '@primeuix/themes/aura'

export const Preset = definePreset(Aura, {
  primitive: {
    iris: {
      50: '#f3f2ff', 100: '#e9e7ff', 200: '#d5d1ff', 300: '#b6adff', 400: '#9180fc', 500: '#7356f6',
      600: '#6338eb', 700: '#5428cf', 800: '#4622a8', 900: '#3b1f86', 950: '#23115a',
    },
  },
  semantic: {
    primary: {
      50: '{iris.50}', 100: '{iris.100}', 200: '{iris.200}', 300: '{iris.300}', 400: '{iris.400}', 500: '{iris.500}',
      600: '{iris.600}', 700: '{iris.700}', 800: '{iris.800}', 900: '{iris.900}', 950: '{iris.950}',
    },
    focusRing: { width: '2px', style: 'solid', color: '{primary.color}', offset: '2px' },
    colorScheme: {
      // 600 instead of Aura's 500 keeps white button text above 4.5:1.
      light: {
        surface: {
          0: '#ffffff', 50: '{zinc.50}', 100: '{zinc.100}', 200: '{zinc.200}', 300: '{zinc.300}', 400: '{zinc.400}',
          500: '{zinc.500}', 600: '{zinc.600}', 700: '{zinc.700}', 800: '{zinc.800}', 900: '{zinc.900}', 950: '{zinc.950}',
        },
        primary: { color: '{primary.600}', contrastColor: '#ffffff', hoverColor: '{primary.700}', activeColor: '{primary.800}' },
      },
      dark: {
        surface: {
          0: '#ffffff', 50: '{zinc.50}', 100: '{zinc.100}', 200: '{zinc.200}', 300: '{zinc.300}', 400: '{zinc.400}',
          500: '{zinc.500}', 600: '{zinc.600}', 700: '{zinc.700}', 800: '{zinc.800}', 900: '{zinc.900}', 950: '#0c0c0f',
        },
        primary: { color: '{primary.400}', contrastColor: '{surface.950}', hoverColor: '{primary.300}', activeColor: '{primary.200}' },
      },
    },
  },
})
