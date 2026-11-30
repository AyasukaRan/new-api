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
import { toIntlLocale } from '@/i18n/languages'

import names from './request-origin-city-names.json'

type NamedLocation = {
  country_code: string
  city: string
  region: string
  latitude: number
  longitude: number
  city_zh?: string
  region_zh?: string
}

type CityName = readonly [number, number, string, string, string]
type RegionName = readonly [string, string, string]

const cities = names.cities as unknown as Record<string, CityName[]>
const regions = names.regions as unknown as Record<string, RegionName>

export const REQUEST_ORIGIN_NAMES_ATTRIBUTION = names.attribution

function placeKey(country: string, name: string): string {
  return `${country.toUpperCase()}|${name.normalize('NFKD').replaceAll(/\p{M}/gu, '').trim().toLowerCase().replaceAll(/\s+/g, ' ')}`
}

function chineseVariant(language: string): 'zh' | 'tw' | undefined {
  const locale = toIntlLocale(language)?.toLowerCase()
  if (!locale?.startsWith('zh')) return undefined
  return /(?:tw|hk|mo|hant)/.test(locale) ? 'tw' : 'zh'
}

function cityTranslation(
  location: NamedLocation,
  city: string,
  traditional: boolean
): string | undefined {
  const candidates = cities[placeKey(location.country_code, city)]
  if (!candidates) return undefined
  const region = regions[placeKey(location.country_code, location.region)]?.[0]
  const matching = region
    ? candidates.filter((entry) => entry[2] === region)
    : candidates
  const nameIndex = traditional ? 4 : 3
  if (region && matching.length === 1) return matching[0][nameIndex]

  let nearest: CityName | undefined
  let nearestDistance = Infinity
  let secondDistance = Infinity
  for (const entry of matching) {
    const longitude = ((entry[1] - location.longitude + 540) % 360) - 180
    const distance =
      Math.hypot(
        entry[0] - location.latitude,
        longitude * Math.cos(((entry[0] + location.latitude) * Math.PI) / 360)
      ) * 111.2
    if (distance < nearestDistance) {
      secondDistance = nearestDistance
      nearestDistance = distance
      nearest = entry
    } else if (distance < secondDistance) {
      secondDistance = distance
    }
  }
  // Coordinates disambiguate names only; never translate to the nearest unrelated city.
  if (nearestDistance <= 80 && secondDistance - nearestDistance >= 20) {
    return nearest?.[nameIndex]
  }
  return undefined
}

export function requestOriginCityName(
  location: NamedLocation,
  language: string
): string {
  const variant = chineseVariant(language)
  if (!variant || !location.city || /\p{Script=Han}/u.test(location.city)) {
    return location.city
  }
  if (variant === 'zh' && location.city_zh) return location.city_zh
  const translated = cityTranslation(location, location.city, variant === 'tw')
  if (translated) return translated
  if (location.city_zh) return location.city_zh

  const district = /^(.*?)\s*\(([^)]+)\)$/.exec(location.city)
  if (district) {
    const parent = cityTranslation(location, district[1], variant === 'tw')
    if (parent) return `${parent}（${district[2]}）`
  }
  return location.city
}

export function requestOriginRegionName(
  location: NamedLocation,
  language: string
): string {
  const variant = chineseVariant(language)
  if (!variant || !location.region || /\p{Script=Han}/u.test(location.region)) {
    return location.region
  }
  if (variant === 'zh' && location.region_zh) return location.region_zh
  const region = regions[placeKey(location.country_code, location.region)]
  return (
    region?.[variant === 'tw' ? 2 : 1] || location.region_zh || location.region
  )
}
