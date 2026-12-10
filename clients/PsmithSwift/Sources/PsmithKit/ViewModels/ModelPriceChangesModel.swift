import Foundation
import Observation

/// The price-change notes a home screen shows. Loaded when the app opens
/// and when it comes back to the foreground; a dismissal is the server's
/// to keep, so it clears on every device.
@MainActor
@Observable
public final class ModelPriceChangesModel {
    public private(set) var changes: [PsmithModelPriceChange] = []
    /// Why the last load failed. The notes on screen stay as they were: a
    /// failed load is not "no changes".
    public private(set) var loadError: String?
    /// Why the last dismissal failed. The note is back on screen.
    public private(set) var dismissError: String?

    private let repository: ModelProvidersRepository

    public init(repository: ModelProvidersRepository) {
        self.repository = repository
    }

    public func load() async {
        do {
            changes = try await repository.listModelPriceChanges()
            loadError = nil
        } catch {
            loadError = PsmithError.display(error)
        }
    }

    /// Takes the note off screen at once and tells the server. If the
    /// server refuses, the note goes back where it was.
    public func dismiss(_ change: PsmithModelPriceChange) async {
        guard let index = changes.firstIndex(where: { $0.id == change.id }) else { return }
        changes.remove(at: index)
        dismissError = nil
        do {
            try await repository.dismissModelPriceChange(id: change.id)
        } catch {
            changes.insert(change, at: min(index, changes.count))
            dismissError = PsmithError.display(error)
        }
    }
}
