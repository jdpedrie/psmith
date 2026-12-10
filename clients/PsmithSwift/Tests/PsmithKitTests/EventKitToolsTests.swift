import EventKit
import Foundation
import Testing
@testable import PsmithKit

/// The calendar_* and reminders_* device tools against an in-memory
/// store. The real EKEventStore behind `FakeEventStore.factory` only
/// manufactures EKEvent / EKReminder / EKCalendar objects; it is never
/// asked for access, never read and never saved to.
@Suite("Calendar and reminders device tools", .serialized)
struct EventKitToolsTests {

    final class FakeEventStore: EventStoring, @unchecked Sendable {
        let factory = EKEventStore()

        var eventStatus: EKAuthorizationStatus = .fullAccess
        var reminderStatus: EKAuthorizationStatus = .fullAccess
        var grantOnRequest = true
        var eventAccessRequests = 0
        var reminderAccessRequests = 0

        var eventCalendars: [EKCalendar] = []
        var reminderLists: [EKCalendar] = []
        var defaultEventCalendar: EKCalendar?
        var defaultReminderList: EKCalendar?

        var events: [String: EKEvent] = [:]
        var savedEvents: [EKEvent] = []
        var removedEvents: [EKEvent] = []
        var lastEventQuery: (start: Date, end: Date, calendars: [EKCalendar]?)?
        var saveError: Error?

        var reminders: [EKReminder] = []
        var savedReminders: [EKReminder] = []
        var lastReminderQuery: (kind: String, calendars: [EKCalendar]?)?

        func calendar(_ title: String, for type: EKEntityType) -> EKCalendar {
            let c = EKCalendar(for: type, eventStore: factory)
            c.title = title
            return c
        }

        func authorizationStatus(for entityType: EKEntityType) -> EKAuthorizationStatus {
            entityType == .event ? eventStatus : reminderStatus
        }
        func requestFullAccessToEvents() async throws -> Bool { noteEventRequest(); return grantOnRequest }
        func requestFullAccessToReminders() async throws -> Bool { noteReminderRequest(); return grantOnRequest }
        private func noteEventRequest() { eventAccessRequests += 1 }
        private func noteReminderRequest() { reminderAccessRequests += 1 }
        func calendars(for entityType: EKEntityType) -> [EKCalendar] {
            entityType == .event ? eventCalendars : reminderLists
        }
        var defaultCalendarForNewEvents: EKCalendar? { defaultEventCalendar }
        func defaultCalendarForNewReminders() -> EKCalendar? { defaultReminderList }

        func newEvent() -> EKEvent { EKEvent(eventStore: factory) }
        func predicateForEvents(withStart startDate: Date, end endDate: Date, calendars: [EKCalendar]?) -> NSPredicate {
            lastEventQuery = (startDate, endDate, calendars)
            return NSPredicate(value: true)
        }
        func events(matching predicate: NSPredicate) -> [EKEvent] {
            events.values.sorted { $0.startDate < $1.startDate }
        }
        func event(withIdentifier identifier: String) -> EKEvent? { events[identifier] }
        func save(_ event: EKEvent, span: EKSpan, commit: Bool) throws {
            if let saveError { throw saveError }
            savedEvents.append(event)
        }
        func remove(_ event: EKEvent, span: EKSpan, commit: Bool) throws {
            removedEvents.append(event)
            events = events.filter { $0.value !== event }
        }

        func newReminder() -> EKReminder { EKReminder(eventStore: factory) }
        func predicateForReminders(in calendars: [EKCalendar]?) -> NSPredicate {
            lastReminderQuery = ("all", calendars)
            return NSPredicate(value: true)
        }
        func predicateForIncompleteReminders(withDueDateStarting startDate: Date?, ending endDate: Date?, calendars: [EKCalendar]?) -> NSPredicate {
            lastReminderQuery = ("incomplete", calendars)
            return NSPredicate(value: true)
        }
        func predicateForCompletedReminders(withCompletionDateStarting startDate: Date?, ending endDate: Date?, calendars: [EKCalendar]?) -> NSPredicate {
            lastReminderQuery = ("completed", calendars)
            return NSPredicate(value: true)
        }
        func reminders(matching predicate: NSPredicate, completion: @escaping @Sendable ([EKReminder]?) -> Void) {
            switch lastReminderQuery?.kind {
            case "incomplete": completion(reminders.filter { !$0.isCompleted })
            case "completed": completion(reminders.filter(\.isCompleted))
            default: completion(reminders)
            }
        }
        func calendarItem(withIdentifier identifier: String) -> EKCalendarItem? {
            reminders.first { $0.calendarItemIdentifier == identifier }
        }
        func save(_ reminder: EKReminder, commit: Bool) throws {
            if let saveError { throw saveError }
            savedReminders.append(reminder)
        }
    }

    /// Installs a fake store behind both tool sets for one test.
    final class Installed {
        let store = FakeEventStore()
        private let previousCalendar: EventStoring
        private let previousReminders: EventStoring
        init() {
            previousCalendar = CalendarTools.store
            previousReminders = RemindersTools.store
            CalendarTools.store = store
            RemindersTools.store = store
            CalendarTools.register()
            RemindersTools.register()
        }
        deinit {
            CalendarTools.store = previousCalendar
            RemindersTools.store = previousReminders
        }
    }

    func call(_ tool: String, _ input: String) async throws -> [String: Any] {
        let handler = try #require(DeviceToolRegistry.shared.handler(for: tool))
        let out = try await handler(Data(input.utf8))
        return try #require(try JSONSerialization.jsonObject(with: out) as? [String: Any])
    }

    func expectError(_ tool: String, _ input: String, _ expected: String) async {
        do {
            _ = try await call(tool, input)
            Issue.record("\(tool) \(input): expected an error")
        } catch {
            #expect(String(describing: error) == expected)
        }
    }

    static let denied = "permission denied: calendar — the user can grant access in system privacy settings"
    static let remindersDenied = "permission denied: reminders — the user can grant access in system privacy settings"
    static let jan2 = Date(timeIntervalSince1970: 1_767_323_045)   // 2026-01-02T03:04:05Z

    // MARK: - Registration

    @Test("register advertises every calendar and reminders tool")
    func registration() {
        _ = Installed()
        let names = DeviceToolRegistry.shared.registeredNames()
        for name in ["calendar_list_events", "calendar_create_event", "calendar_update_event", "calendar_delete_event",
                     "reminders_list", "reminders_create", "reminders_complete"] {
            #expect(names.contains(name))
        }
    }

    // MARK: - Calendar permission

    @Test("calendar: denied and restricted refuse without asking; undetermined and write-only ask for full access")
    func calendarPermission() async throws {
        let env = Installed()
        let list = #"{"start_date":"2026-01-01T00:00:00Z","end_date":"2026-01-03T00:00:00Z"}"#

        for status in [EKAuthorizationStatus.denied, .restricted] {
            env.store.eventStatus = status
            await expectError("calendar_list_events", list, Self.denied)
        }
        #expect(env.store.eventAccessRequests == 0)

        for status in [EKAuthorizationStatus.notDetermined, .writeOnly] {
            env.store.eventStatus = status
            env.store.grantOnRequest = false
            await expectError("calendar_list_events", list, Self.denied)
            env.store.grantOnRequest = true
            let out = try await call("calendar_list_events", list)
            #expect((out["events"] as? [Any])?.isEmpty == true)
        }
        #expect(env.store.eventAccessRequests == 4)

        env.store.eventStatus = .fullAccess
        _ = try await call("calendar_list_events", list)
        #expect(env.store.eventAccessRequests == 4)
    }

    @Test("calendar: every handler checks permission before touching the store")
    func calendarPermissionEveryHandler() async {
        let env = Installed()
        env.store.eventStatus = .denied
        await expectError("calendar_create_event",
            #"{"title":"t","start":"2026-01-02T03:04:05Z","end":"2026-01-02T04:04:05Z"}"#, Self.denied)
        await expectError("calendar_update_event", #"{"id":"x"}"#, Self.denied)
        await expectError("calendar_delete_event", #"{"id":"x"}"#, Self.denied)
        #expect(env.store.savedEvents.isEmpty && env.store.removedEvents.isEmpty)
    }

    // MARK: - Calendar handlers

    @Test("list: passes the window and calendar filter to the store and returns each event's fields")
    func listEvents() async throws {
        let env = Installed()
        let work = env.store.calendar("Work", for: .event)
        let home = env.store.calendar("Home", for: .event)
        env.store.eventCalendars = [work, home]
        let e = env.store.newEvent()
        e.title = "Standup"
        e.startDate = Self.jan2
        e.endDate = Self.jan2.addingTimeInterval(900)
        e.location = "Room 4"
        e.notes = "bring coffee"
        e.calendar = work
        env.store.events["evt-1"] = e

        let out = try await call("calendar_list_events",
            #"{"start_date":"2026-01-01T00:00:00Z","end_date":"2026-01-03T00:00:00Z","calendar":"work"}"#)
        let events = try #require(out["events"] as? [[String: Any]])
        try #require(events.count == 1)
        #expect(events[0]["title"] as? String == "Standup")
        #expect(events[0]["start"] as? String == "2026-01-02T03:04:05Z")
        #expect(events[0]["end"] as? String == "2026-01-02T03:19:05Z")
        #expect(events[0]["location"] as? String == "Room 4")
        #expect(events[0]["notes"] as? String == "bring coffee")
        #expect(events[0]["calendar"] as? String == "Work")
        #expect(events[0]["allDay"] as? Bool == false)
        #expect((events[0]["id"] as? String)?.isEmpty == false)

        let query = try #require(env.store.lastEventQuery)
        #expect(query.start == Date(timeIntervalSince1970: 1_767_225_600))
        #expect(query.end == Date(timeIntervalSince1970: 1_767_398_400))
        #expect(query.calendars?.map(\.title) == ["Work"])

        // No filter, an empty one, and one that matches nothing all search every calendar.
        for filter in ["", #","calendar":"""#, #","calendar":"Nope""#] {
            _ = try await call("calendar_list_events",
                #"{"start_date":"2026-01-01T00:00:00Z","end_date":"2026-01-03T00:00:00Z"\#(filter)}"#)
            #expect(env.store.lastEventQuery?.calendars == nil)
        }

        do {
            _ = try await call("calendar_list_events", #"{"start_date":"yesterday","end_date":"2026-01-03T00:00:00Z"}"#)
            Issue.record("expected a decoding error")
        } catch is DecodingError {
        } catch { Issue.record("unexpected \(error)") }
    }

    @Test("create: saves the event on the named calendar, else the default, else the first")
    func createEvent() async throws {
        let env = Installed()
        let work = env.store.calendar("Work", for: .event)
        let home = env.store.calendar("Home", for: .event)
        env.store.eventCalendars = [home, work]
        env.store.defaultEventCalendar = home

        let out = try await call("calendar_create_event", """
            {"title":"Dentist","start":"2026-01-02T03:04:05Z","end":"2026-01-02T04:04:05Z",
             "location":"High St","notes":"x-ray","calendar":"WORK"}
            """)
        #expect(out["title"] as? String == "Dentist")
        #expect(out["calendar"] as? String == "Work")
        #expect(out["location"] as? String == "High St")
        #expect(out["notes"] as? String == "x-ray")
        #expect(out["start"] as? String == "2026-01-02T03:04:05Z")
        let saved = try #require(env.store.savedEvents.last)
        #expect(saved.title == "Dentist")
        #expect(saved.startDate == Self.jan2)
        #expect(saved.endDate == Self.jan2.addingTimeInterval(3600))
        #expect(saved.calendar === work)

        let bare = #"{"title":"Bare","start":"2026-01-02T03:04:05Z","end":"2026-01-02T04:04:05Z"}"#
        var created = try await call("calendar_create_event", bare)
        #expect(created["calendar"] as? String == "Home")
        #expect(created["location"] == nil)

        created = try await call("calendar_create_event", String(bare.dropLast()) + #","calendar":"Unknown"}"#)
        #expect(created["calendar"] as? String == "Home")

        env.store.defaultEventCalendar = nil
        env.store.eventCalendars = [work, home]
        created = try await call("calendar_create_event", bare)
        #expect(created["calendar"] as? String == "Work")

        env.store.eventCalendars = []
        let before = env.store.savedEvents.count
        await expectError("calendar_create_event", bare, "no writable calendar available")
        #expect(env.store.savedEvents.count == before)
    }

    @Test("create: a store failure reaches the model")
    func createEventSaveFails() async {
        let env = Installed()
        env.store.defaultEventCalendar = env.store.calendar("Home", for: .event)
        env.store.saveError = DeviceToolError.message("calendar is read-only")
        await expectError("calendar_create_event",
            #"{"title":"t","start":"2026-01-02T03:04:05Z","end":"2026-01-02T04:04:05Z"}"#, "calendar is read-only")
    }

    @Test("update: changes only the fields given; an unknown id is an error")
    func updateEvent() async throws {
        let env = Installed()
        let cal = env.store.calendar("Home", for: .event)
        let e = env.store.newEvent()
        e.title = "Old"
        e.startDate = Self.jan2
        e.endDate = Self.jan2.addingTimeInterval(600)
        e.location = "Here"
        e.calendar = cal
        env.store.events["evt-1"] = e

        var out = try await call("calendar_update_event", #"{"id":"evt-1","title":"New"}"#)
        #expect(out["title"] as? String == "New")
        #expect(out["location"] as? String == "Here")
        #expect(e.startDate == Self.jan2)
        #expect(env.store.savedEvents.count == 1)

        out = try await call("calendar_update_event", """
            {"id":"evt-1","start":"2026-01-02T05:00:00Z","end":"2026-01-02T06:00:00Z","location":"There","notes":"moved"}
            """)
        #expect(out["title"] as? String == "New")
        #expect(out["start"] as? String == "2026-01-02T05:00:00Z")
        #expect(out["end"] as? String == "2026-01-02T06:00:00Z")
        #expect(e.location == "There")
        #expect(e.notes == "moved")

        await expectError("calendar_update_event", #"{"id":"ghost","title":"x"}"#, "event 'ghost' not found")
        #expect(env.store.savedEvents.count == 2)
    }

    @Test("delete: removes the event and echoes its id; an unknown id is an error")
    func deleteEvent() async throws {
        let env = Installed()
        let e = env.store.newEvent()
        e.title = "Doomed"
        e.startDate = Self.jan2
        e.endDate = Self.jan2
        env.store.events["evt-1"] = e

        let out = try await call("calendar_delete_event", #"{"id":"evt-1"}"#)
        #expect(out["deleted"] as? String == "evt-1")
        #expect(env.store.removedEvents.count == 1)
        #expect(env.store.removedEvents.first === e)
        await expectError("calendar_delete_event", #"{"id":"evt-1"}"#, "event 'evt-1' not found")
        #expect(env.store.removedEvents.count == 1)
    }

    // MARK: - Reminders

    @Test("reminders: denied and restricted refuse; undetermined and write-only ask; every handler checks")
    func remindersPermission() async throws {
        let env = Installed()
        for status in [EKAuthorizationStatus.denied, .restricted] {
            env.store.reminderStatus = status
            await expectError("reminders_list", "{}", Self.remindersDenied)
            await expectError("reminders_create", #"{"title":"t"}"#, Self.remindersDenied)
            await expectError("reminders_complete", #"{"id":"x"}"#, Self.remindersDenied)
        }
        #expect(env.store.reminderAccessRequests == 0)

        for status in [EKAuthorizationStatus.notDetermined, .writeOnly] {
            env.store.reminderStatus = status
            env.store.grantOnRequest = false
            await expectError("reminders_list", "", Self.remindersDenied)
            env.store.grantOnRequest = true
            let out = try await call("reminders_list", "")
            #expect((out["reminders"] as? [Any])?.isEmpty == true)
        }
        #expect(env.store.reminderAccessRequests == 4)
        // Calendar access is a separate grant and was never requested.
        #expect(env.store.eventAccessRequests == 0)
    }

    @Test("create then list then complete a reminder")
    func reminderLifecycle() async throws {
        let env = Installed()
        let groceries = env.store.calendar("Groceries", for: .reminder)
        let inbox = env.store.calendar("Inbox", for: .reminder)
        env.store.reminderLists = [inbox, groceries]
        env.store.defaultReminderList = inbox

        let created = try await call("reminders_create", """
            {"title":"Buy milk","due_date":"2026-01-02T03:04:00Z","list":"groceries","notes":"oat"}
            """)
        #expect(created["title"] as? String == "Buy milk")
        #expect(created["list"] as? String == "Groceries")
        #expect(created["notes"] as? String == "oat")
        #expect(created["completed"] as? Bool == false)
        #expect(created["due_date"] as? String == "2026-01-02T03:04:00Z")
        let saved = try #require(env.store.savedReminders.last)
        #expect(saved.calendar === groceries)
        let id = try #require(created["id"] as? String)
        #expect(id == saved.calendarItemIdentifier)

        let plain = try await call("reminders_create", #"{"title":"Call mum"}"#)
        #expect(plain["list"] as? String == "Inbox")
        #expect(plain["due_date"] == nil)
        #expect(plain["notes"] == nil)
        env.store.reminders = env.store.savedReminders

        var listed = try await call("reminders_list", "{}")
        #expect((listed["reminders"] as? [[String: Any]])?.compactMap { $0["title"] as? String } == ["Buy milk", "Call mum"])
        #expect(env.store.lastReminderQuery?.kind == "all")
        #expect(env.store.lastReminderQuery?.calendars == nil)

        let done = try await call("reminders_complete", #"{"id":"\#(id)"}"#)
        #expect(done["completed"] as? String == id)
        #expect(saved.isCompleted)
        #expect(env.store.savedReminders.count == 3)

        listed = try await call("reminders_list", #"{"completed":true,"list":"GROCERIES"}"#)
        #expect((listed["reminders"] as? [[String: Any]])?.compactMap { $0["title"] as? String } == ["Buy milk"])
        #expect(env.store.lastReminderQuery?.kind == "completed")
        #expect(env.store.lastReminderQuery?.calendars?.map(\.title) == ["Groceries"])

        listed = try await call("reminders_list", #"{"completed":false,"list":"No such list"}"#)
        #expect((listed["reminders"] as? [[String: Any]])?.compactMap { $0["title"] as? String } == ["Call mum"])
        #expect(env.store.lastReminderQuery?.kind == "incomplete")
        #expect(env.store.lastReminderQuery?.calendars == nil)

        await expectError("reminders_complete", #"{"id":"ghost"}"#, "reminder 'ghost' not found")
    }

    @Test("create reminder: falls back to the first list, and fails cleanly with none")
    func reminderListFallback() async throws {
        let env = Installed()
        let only = env.store.calendar("Only", for: .reminder)
        env.store.reminderLists = [only]
        let out = try await call("reminders_create", #"{"title":"x","list":""}"#)
        #expect(out["list"] as? String == "Only")

        env.store.reminderLists = []
        let before = env.store.savedReminders.count
        await expectError("reminders_create", #"{"title":"x"}"#, "no writable reminders list available")
        #expect(env.store.savedReminders.count == before)
    }
}
