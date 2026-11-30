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

  it.each([
    ['Portland', 'Oregon', 'US', 45.52, -122.67, '波特兰', '波特蘭'],
    ['Cape Town', 'Western Cape', 'ZA', -33.93, 18.42, '开普敦', '開普敦'],
  ])(
    'renders %s in the requested Chinese script',
    (
      city,
      region,
      country_code,
      latitude,
      longitude,
      simplified,
      traditional
    ) => {
      const location = { city, region, country_code, latitude, longitude }
      expect(requestOriginCityName(location, 'zhCN')).toBe(simplified)
      expect(requestOriginCityName(location, 'zhTW')).toBe(traditional)
    }
  )

  it('normalizes recorded Chinese city and region names through their geographic aliases', () => {
    const location = {
      country_code: 'US',
      region: '俄勒岡州',
      city: '波特蘭',
      latitude: 45.52,
      longitude: -122.67,
    }
    expect(requestOriginCityName(location, 'zhCN')).toBe('波特兰')
    expect(requestOriginCityName({ ...location, city: '波特兰' }, 'zhTW')).toBe(
      '波特蘭'
    )
    expect(requestOriginRegionName(location, 'zhCN')).toBe('俄勒冈州')
    expect(requestOriginRegionName(location, 'zhTW')).toBe('奧勒岡州')
    expect(
      requestOriginCityName(
        { ...location, city: 'Portland', city_zh: '波特蘭' },
        'zhCN'
      )
    ).toBe('波特兰')
    expect(
      requestOriginRegionName(
        { ...location, region: 'Oregon', region_zh: '俄勒岡州' },
        'zhCN'
      )
    ).toBe('俄勒冈州')
  })

  it.each([
    ['Pudong (Pudong Xinqu)', 'Shanghai', 31.24, 121.5, '上海浦东（浦东新区）'],
    [
      'Jinrongjie (Xicheng District)',
      'Beijing',
      39.91,
      116.36,
      '金融街（西城区）',
    ],
    ['Changning', 'Shanghai', 31.22, 121.42, '长宁'],
  ])(
    'translates the recorded district %s using country, region and coordinates',
    (city, region, latitude, longitude, expected) => {
      expect(
        requestOriginCityName(
          { country_code: 'CN', city, region, latitude, longitude },
          'zhCN'
        )
      ).toBe(expected)
    }
  )

  it('does not substitute Shanghai Changning for another region or inconsistent coordinates', () => {
    const location = {
      country_code: 'CN',
      region: 'Shanghai',
      city: 'Changning',
      latitude: 31.22,
      longitude: 121.42,
    }
    expect(
      requestOriginCityName({ ...location, region: 'Beijing' }, 'zhCN')
    ).toBe('Changning')
    expect(
      requestOriginCityName(
        { ...location, latitude: 39.9, longitude: 116.4 },
        'zhCN'
      )
    ).toBe('Changning')
    expect(requestOriginCityName({ ...location, city: '長寧' }, 'zhCN')).toBe(
      '长宁'
    )
    expect(
      requestOriginCityName({ ...location, city: '不明測試鎮' }, 'zhCN')
    ).toBe('不明測試鎮')
  })

  it('distinguishes Fuzhou city from its Gulou district and Jiangxi Fuzhou', () => {
    const location = {
      country_code: 'CN',
      region: 'Fujian',
      city: 'Fuzhou',
      latitude: 26.07,
      longitude: 119.3,
    }
    expect(requestOriginCityName(location, 'zhCN')).toBe('福州')
    expect(requestOriginCityName(location, 'zhTW')).toBe('福州')
    expect(requestOriginCityName({ ...location, city: 'Gulou' }, 'zhCN')).toBe(
      '鼓楼区'
    )
    expect(
      requestOriginCityName(
        { ...location, region: 'Jiangxi', latitude: 27.96, longitude: 116.33 },
        'zhCN'
      )
    ).toBe('抚州')
    expect(
      requestOriginCityName({ ...location, region: 'Jiangxi' }, 'zhCN')
    ).toBe('Fuzhou')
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
