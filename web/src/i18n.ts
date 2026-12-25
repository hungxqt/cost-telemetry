// Minimal message catalogue. A dedicated i18n library is not needed until the
// UI grows beyond a handful of screens.
export type Locale = 'vi' | 'en'

const messages = {
  vi: {
    title: 'Cost Telemetry',
    apiVersion: 'Phiên bản API',
    loading: 'Đang tải…',
    apiUnavailable: 'Không kết nối được API',
    switchLanguage: 'English',
  },
  en: {
    title: 'Cost Telemetry',
    apiVersion: 'API version',
    loading: 'Loading…',
    apiUnavailable: 'Cannot reach the API',
    switchLanguage: 'Tiếng Việt',
  },
} as const

export type MessageKey = keyof (typeof messages)['vi']

export function translate(locale: Locale, key: MessageKey): string {
  return messages[locale][key]
}
