import { describe, expect, it } from 'vitest'

import {
  requestOriginCityName,
  requestOriginRegionName,
} from '../request-origin-names'

const beijing = {
  country_code: 'CN',
  city: 'Beijing',
  region: 'Beijing',
  latitude: 39.9,
  longitude: 116.4,
}

describe('request origin city names', () => {
  it('uses Chinese names without changing the recorded identity or coordinates', () => {
    expect(requestOriginCityName(beijing, 'zhCN')).toBe('北京')
    expect(requestOriginRegionName(beijing, 'zh-CN')).toMatch(/北京/)
    expect(beijing.city).toBe('Beijing')
    expect(beijing.latitude).toBe(39.9)
  })

  it('translates recorded US cities with their country and state context', () => {
    for (const [city, latitude, longitude] of [
      ['Hillsboro', 45.52, -122.99],
      ['Portland', 45.52, -122.67],
    ] as const) {
      const location = {
        country_code: 'US',
        region: 'Oregon',
        city,
        latitude,
        longitude,
      }
      expect(requestOriginCityName(location, 'zhCN')).toMatch(/\p{Script=Han}/u)
      expect(requestOriginRegionName(location, 'zhTW')).toMatch(
        /\p{Script=Han}/u
      )
    }
    expect(
      requestOriginCityName(
        {
          country_code: 'US',
          region: 'Virginia',
          city: 'Reston',
          latitude: 38.97,
          longitude: -77.34,
        },
        'zh-CN'
      )
    ).toMatch(/\p{Script=Han}/u)
  })

  it('uses a local database Chinese name before the supplementary city index', () => {
    expect(
      requestOriginCityName({ ...beijing, city_zh: '北京市' }, 'zhCN')
    ).toBe('北京市')
    expect(
      requestOriginRegionName({ ...beijing, region_zh: '北京市' }, 'zhCN')
    ).toBe('北京市')
  })

  it('keeps unknown places and different countries in their original form', () => {
    expect(
      requestOriginCityName({ ...beijing, city: 'Unlisted place' }, 'zhCN')
    ).toBe('Unlisted place')
    expect(
      requestOriginCityName(
        {
          ...beijing,
          country_code: 'US',
          region: '',
          latitude: 40,
          longitude: -100,
        },
        'zhCN'
      )
    ).toBe('Beijing')
    expect(
      requestOriginCityName(
        { ...beijing, region: '', latitude: 0, longitude: 0 },
        'zhCN'
      )
    ).toBe('Beijing')
  })

  it('responds to language changes and preserves original names outside Chinese', () => {
    for (const language of ['en', 'fr', 'ja', 'ru', 'vi', 'invalid-language']) {
      expect(requestOriginCityName(beijing, language)).toBe('Beijing')
      expect(requestOriginRegionName(beijing, language)).toBe('Beijing')
    }
    expect(requestOriginCityName(beijing, 'zhTW')).toBe('北京')
    expect(requestOriginCityName(beijing, 'zh-Hant')).toBe('北京')
    expect(requestOriginCityName({ ...beijing, city: '北京' }, 'zhCN')).toBe(
      '北京'
    )
  })
})
