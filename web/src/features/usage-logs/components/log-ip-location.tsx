/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'

import { TruncatedCell } from '@/components/data-table'
import {
  requestOriginCityName,
  requestOriginRegionName,
} from '@/features/dashboard/lib/request-origin-names'
import type { RequestOriginLocation } from '@/features/dashboard/lib/request-origins-api'
import { toIntlLocale } from '@/i18n/languages'

export default function LogIPLocation(props: {
  location: RequestOriginLocation
}) {
  const { t, i18n } = useTranslation()
  const language = i18n.resolvedLanguage || i18n.language
  const locale = toIntlLocale(language)
  const countries = useMemo(
    () => new Intl.DisplayNames([locale ?? 'en'], { type: 'region' }),
    [locale]
  )
  const { location } = props
  const country = /^[A-Z]{2}$/.test(location.country_code)
    ? countries.of(location.country_code) || location.country
    : location.country
  const region = requestOriginRegionName(location, language)
  const city = requestOriginCityName(location, language)
  const full = [...new Set([country, region, city].filter(Boolean))].join(' · ')
  const parts =
    location.country_code === 'CN' ? [region, city] : [country, city || region]
  const label = [...new Set(parts.filter(Boolean))].join(' · ') || country
  if (!label) return null
  return (
    <div
      role='note'
      aria-label={t('IP location')}
      className='text-muted-foreground flex min-w-0 items-baseline gap-1.5 font-sans text-[11px] font-normal'
    >
      <span aria-hidden='true' className='shrink-0'>
        ·
      </span>
      <TruncatedCell tabIndex={0} tooltipContent={full}>
        {label}
      </TruncatedCell>
    </div>
  )
}
