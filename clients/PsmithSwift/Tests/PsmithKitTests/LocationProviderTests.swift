import Contacts
import CoreLocation
import Foundation
import MapKit
import Testing
@testable import PsmithKit

/// LocationProvider and the location half of DeviceFactsProvider, with
/// the location manager and geocoder replaced: no permission prompt, no
/// geocoding request, and a defaults suite of its own.
@Suite("Location provider", .serialized)
@MainActor
struct LocationProviderTests {

    final class FakeManager: LocationManaging {
        var authorizationStatus: CLAuthorizationStatus
        weak var delegate: CLLocationManagerDelegate?
        var desiredAccuracy: CLLocationAccuracy = 0
        var alwaysRequests = 0
        var locationRequests = 0
        init(_ status: CLAuthorizationStatus) { authorizationStatus = status }
        func requestAlwaysAuthorization() { alwaysRequests += 1 }
        func requestLocation() { locationRequests += 1 }
    }

    final class FakeGeocoder: ReverseGeocoding, @unchecked Sendable {
        var placemarks: [CLPlacemark]? = nil
        var requests: [CLLocation] = []
        func reverseGeocodeLocation(_ location: CLLocation, completionHandler: @escaping @Sendable ([CLPlacemark]?, (any Error)?) -> Void) {
            requests.append(location)
            completionHandler(placemarks, placemarks == nil ? NSError(domain: "geo", code: 1) : nil)
        }
    }

    struct Rig {
        let provider: LocationProvider
        let manager: FakeManager
        let geocoder: FakeGeocoder
        let defaults: UserDefaults
        let suite: String
        func cleanup() { defaults.removePersistentDomain(forName: suite) }
    }

    func rig(_ status: CLAuthorizationStatus, suite: String = "psmith-loc-\(UUID().uuidString)") -> Rig {
        let defaults = UserDefaults(suiteName: suite)!
        let manager = FakeManager(status)
        let geocoder = FakeGeocoder()
        let provider = LocationProvider(manager: manager, geocoder: geocoder, defaults: defaults)
        return Rig(provider: provider, manager: manager, geocoder: geocoder, defaults: defaults, suite: suite)
    }

    static func placemark(city: String, state: String, country: String = "") -> CLPlacemark {
        let address = CNMutablePostalAddress()
        address.city = city
        address.state = state
        address.country = country
        return MKPlacemark(coordinate: CLLocationCoordinate2D(latitude: 53.8, longitude: -1.55), postalAddress: address)
    }

    static let leeds = CLLocation(latitude: 53.80081, longitude: -1.54912)

    @Test("init adopts the manager's status, becomes its delegate and asks for hundred-metre accuracy")
    func initialState() {
        let r = rig(.denied)
        defer { r.cleanup() }
        #expect(r.provider.authorization == .denied)
        #expect(r.manager.delegate === r.provider)
        #expect(r.manager.desiredAccuracy == kCLLocationAccuracyHundredMeters)
        #expect(r.provider.lastCoords == nil && r.provider.lastCity == nil && r.provider.lastFixAt == nil)
        #expect(r.provider.freshFact() == nil)
    }

    @Test("requestPermissionAndFix: asks when undetermined, fixes when authorized, does nothing when refused")
    func requestPermissionAndFix() {
        let undetermined = rig(.notDetermined)
        defer { undetermined.cleanup() }
        undetermined.provider.requestPermissionAndFix()
        #expect(undetermined.manager.alwaysRequests == 1)
        #expect(undetermined.manager.locationRequests == 0)

        let authorized = rig(.authorizedAlways)
        defer { authorized.cleanup() }
        authorized.provider.requestPermissionAndFix()
        #expect(authorized.manager.alwaysRequests == 0)
        #expect(authorized.manager.locationRequests == 1)

        for status in [CLAuthorizationStatus.denied, .restricted] {
            let refused = rig(status)
            defer { refused.cleanup() }
            refused.provider.requestPermissionAndFix()
            #expect(refused.manager.alwaysRequests == 0)
            #expect(refused.manager.locationRequests == 0)
        }
    }

    @Test("refreshIfAuthorized fixes only when already authorized, and never prompts")
    func refreshIfAuthorized() {
        let authorized = rig(.authorizedAlways)
        defer { authorized.cleanup() }
        authorized.provider.refreshIfAuthorized()
        #expect(authorized.manager.locationRequests == 1)

        for status in [CLAuthorizationStatus.notDetermined, .denied, .restricted] {
            let other = rig(status)
            defer { other.cleanup() }
            other.provider.refreshIfAuthorized()
            #expect(other.manager.locationRequests == 0)
            #expect(other.manager.alwaysRequests == 0)
        }
    }

    @Test("an authorization change is published, and asks for a fix only once granted")
    func authorizationChange() async {
        let r = rig(.notDetermined)
        defer { r.cleanup() }
        var fixes = 0
        r.provider.authorizationChanged(to: .denied, requestLocation: { fixes += 1 })
        await waitUntil { r.provider.authorization == .denied }
        #expect(r.provider.authorization == .denied)
        #expect(fixes == 0)

        r.provider.authorizationChanged(to: .authorizedAlways, requestLocation: { fixes += 1 })
        await waitUntil { r.provider.authorization == .authorizedAlways }
        #expect(r.provider.authorization == .authorizedAlways)
        #expect(fixes == 1)
    }

    @Test("a fix records coordinates to four places, then the geocoded city, and persists both")
    func fixAndGeocode() async throws {
        let r = rig(.authorizedAlways)
        defer { r.cleanup() }
        r.geocoder.placemarks = [Self.placemark(city: "Leeds", state: "England")]

        r.provider.locationManager(CLLocationManager(), didUpdateLocations: [
            CLLocation(latitude: 1, longitude: 1), Self.leeds,
        ])
        await waitUntil { r.provider.lastCity != nil }

        #expect(r.provider.lastCoords == "53.8008,-1.5491")
        #expect(r.provider.lastCity == "Leeds, England")
        let at = try #require(r.provider.lastFixAt)
        #expect(abs(at.timeIntervalSinceNow) < 5)
        #expect(r.geocoder.requests.count == 1)
        #expect(r.geocoder.requests.first?.coordinate.latitude == Self.leeds.coordinate.latitude)

        let fact = try #require(r.provider.freshFact())
        #expect(fact.coords == "53.8008,-1.5491")
        #expect(fact.city == "Leeds, England")

        let stored = try #require(r.defaults.dictionary(forKey: "psmith.location.lastFix"))
        #expect(stored["coords"] as? String == "53.8008,-1.5491")
        #expect(stored["city"] as? String == "Leeds, England")
        #expect(stored["at"] as? TimeInterval == at.timeIntervalSince1970)

        // A relaunch within the TTL answers from disk before any fix.
        let relaunched = rig(.authorizedAlways, suite: r.suite)
        #expect(relaunched.provider.lastCoords == "53.8008,-1.5491")
        #expect(relaunched.provider.lastCity == "Leeds, England")
        #expect(relaunched.provider.freshFact()?.coords == "53.8008,-1.5491")
        #expect(relaunched.manager.locationRequests == 0)
    }

    @Test("a failed geocode keeps the coordinates and the previous city")
    func geocodeFails() async throws {
        let r = rig(.authorizedAlways)
        defer { r.cleanup() }
        r.geocoder.placemarks = [Self.placemark(city: "Leeds", state: "England")]
        r.provider.locationManager(CLLocationManager(), didUpdateLocations: [Self.leeds])
        await waitUntil { r.provider.lastCity != nil }

        r.geocoder.placemarks = nil
        r.provider.locationManager(CLLocationManager(), didUpdateLocations: [CLLocation(latitude: 51.5, longitude: -0.12)])
        await waitUntil { r.provider.lastCoords == "51.5000,-0.1200" }
        try? await Task.sleep(nanoseconds: 50_000_000)
        #expect(r.provider.lastCoords == "51.5000,-0.1200")
        #expect(r.provider.lastCity == "Leeds, England")
        let stored = try #require(r.defaults.dictionary(forKey: "psmith.location.lastFix"))
        #expect(stored["coords"] as? String == "51.5000,-0.1200")
    }

    @Test("an empty update and a manager failure change nothing")
    func emptyUpdateAndFailure() async {
        let r = rig(.authorizedAlways)
        defer { r.cleanup() }
        r.provider.locationManager(CLLocationManager(), didUpdateLocations: [])
        r.provider.locationManager(CLLocationManager(), didFailWithError: NSError(domain: kCLErrorDomain, code: 0))
        try? await Task.sleep(nanoseconds: 50_000_000)
        #expect(r.provider.lastCoords == nil)
        #expect(r.geocoder.requests.isEmpty)
        #expect(r.defaults.dictionary(forKey: "psmith.location.lastFix") == nil)
    }

    @Test("a cached fix older than fifteen minutes is loaded but not offered; a malformed one is ignored")
    func staleAndMalformedCache() {
        let suite = "psmith-loc-\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        defaults.set(["coords": "1.0000,2.0000", "at": Date().addingTimeInterval(-16 * 60).timeIntervalSince1970],
                     forKey: "psmith.location.lastFix")
        let stale = rig(.authorizedAlways, suite: suite)
        #expect(stale.provider.lastCoords == "1.0000,2.0000")
        #expect(stale.provider.lastCity == nil)
        #expect(stale.provider.freshFact() == nil)

        defaults.set(["coords": "1.0000,2.0000", "at": Date().addingTimeInterval(-14 * 60).timeIntervalSince1970],
                     forKey: "psmith.location.lastFix")
        let fresh = rig(.authorizedAlways, suite: suite)
        #expect(fresh.provider.freshFact()?.coords == "1.0000,2.0000")
        #expect(fresh.provider.freshFact()?.city == nil)

        defaults.set(["coords": 12, "at": "yesterday"], forKey: "psmith.location.lastFix")
        let malformed = rig(.authorizedAlways, suite: suite)
        #expect(malformed.provider.lastCoords == nil)
        #expect(malformed.provider.lastFixAt == nil)
    }

    @Test("place names: city and region when both exist, whichever exists otherwise")
    func formatPlace() {
        func f(_ l: String?, _ s: String?, _ a: String?, _ c: String?) -> String? {
            LocationProvider.formatPlace(locality: l, subAdministrativeArea: s, administrativeArea: a, country: c)
        }
        #expect(f("Austin", "Travis", "TX", "United States") == "Austin, TX")
        #expect(f(nil, "Travis", "TX", "United States") == "Travis, TX")
        #expect(f("Reykjavík", nil, nil, "Iceland") == "Reykjavík, Iceland")
        #expect(f("Nowhere", nil, nil, nil) == "Nowhere")
        #expect(f(nil, nil, nil, "Iceland") == "Iceland")
        #expect(f(nil, nil, nil, nil) == nil)
    }

    // MARK: - DeviceFactsProvider

    @Test("gather returns locale, timezone and platform, and only what was asked for")
    func gatherBasics() throws {
        let previous = LocationFactPreference.enabled
        LocationFactPreference.enabled = false
        defer { LocationFactPreference.enabled = previous }

        let all = DeviceFactsProvider().gather()
        #expect(Set(all.map(\.key)) == [.locale, .timezone, .platform])
        #expect(all.first { $0.key == .timezone }?.value == TimeZone.current.identifier)
        #expect(all.first { $0.key == .locale }?.value == Locale.current.identifier(.bcp47))
        let platform = try #require(all.first { $0.key == .platform }?.value)
        let v = ProcessInfo.processInfo.operatingSystemVersion
        #expect(platform.hasPrefix("macOS \(v.majorVersion).\(v.minorVersion) / "))
        #expect(platform.count > "macOS \(v.majorVersion).\(v.minorVersion) / ".count)

        #expect(DeviceFactsProvider().gather([.timezone]).map(\.key) == [.timezone])
        #expect(DeviceFactsProvider().gather([]).isEmpty)
        #expect(DeviceFactsProvider().gather([.locationCity, .locationCoords]).isEmpty)
        #expect(Set<PsmithDeviceFactKey>.defaults == Set(PsmithDeviceFactKey.allCases))
    }

    @Test("with the location preference on, a fresh fix rides along and a new one is requested")
    func gatherLocation() async {
        let previous = LocationFactPreference.enabled
        LocationFactPreference.enabled = true
        defer { LocationFactPreference.enabled = previous }
        #expect(LocationFactPreference.enabled)

        let r = rig(.authorizedAlways)
        defer { r.cleanup() }
        let facts = DeviceFactsProvider(location: r.provider)

        // No fix yet: no location facts, but one is asked for.
        #expect(Set(facts.gather().map(\.key)) == [.locale, .timezone, .platform])
        await waitUntil { r.manager.locationRequests == 1 }
        #expect(r.manager.locationRequests == 1)

        r.geocoder.placemarks = [Self.placemark(city: "Leeds", state: "England")]
        r.provider.locationManager(CLLocationManager(), didUpdateLocations: [Self.leeds])
        await waitUntil { r.provider.lastCity != nil }

        let withFix = facts.gather()
        #expect(withFix.first { $0.key == .locationCoords }?.value == "53.8008,-1.5491")
        #expect(withFix.first { $0.key == .locationCity }?.value == "Leeds, England")

        #expect(facts.gather([.locationCoords]).map(\.key) == [.locationCoords])
        #expect(facts.gather([.locationCity]).map(\.value) == ["Leeds, England"])
        #expect(facts.gather([.timezone]).map(\.key) == [.timezone])
    }

    @Test("with the preference on but no city yet, only coordinates are sent")
    func gatherCoordsOnly() async {
        let previous = LocationFactPreference.enabled
        LocationFactPreference.enabled = true
        defer { LocationFactPreference.enabled = previous }
        let r = rig(.authorizedAlways)
        defer { r.cleanup() }
        r.provider.locationManager(CLLocationManager(), didUpdateLocations: [Self.leeds])
        await waitUntil { r.provider.lastCoords != nil }
        let got = DeviceFactsProvider(location: r.provider).gather([.locationCity, .locationCoords])
        #expect(got == [PsmithDeviceFact(key: .locationCoords, value: "53.8008,-1.5491")])
    }
}
