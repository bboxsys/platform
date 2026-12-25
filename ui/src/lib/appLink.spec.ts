// @vitest-environment jsdom
import { describe, expect, it } from 'vitest'
import { appLinkPath } from './appLink'

describe('appLinkPath', () => {
  it('answers the path, query and fragment of an address of the page\'s origin', () => {
    expect(appLinkPath('/map?lake=Lake%20Fork&lat=32.8#x')).toBe('/map?lake=Lake%20Fork&lat=32.8#x')
    expect(appLinkPath(`${location.origin}/waypoints`)).toBe('/waypoints')
    expect(appLinkPath('map?zoom=14')).toBe('/map?zoom=14')
  })

  it('answers null for an address that leaves the app', () => {
    for (const href of [
      'https://elsewhere.example.com/map', '//elsewhere.example.com/map', '/\\elsewhere.example.com/map', 'mailto:a@example.com',
      'javascript:void(0)', 'webexteams://im?space=1', 'http://[',
    ]) {
      expect(appLinkPath(href), href).toBeNull()
    }
  })
})
