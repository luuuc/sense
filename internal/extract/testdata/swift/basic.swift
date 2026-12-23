import SwiftUI
import struct Foundation.Date

protocol Loadable: AnyObject {
    var isLoading: Bool { get }
    func load() async
}

public final class OrdersModel: ObservableObject, Loadable {
    @Published private(set) var orders: [Order] = []
    private let cache = Cache<Order>()
    var isLoading: Bool { pending() > 0 }

    init(repo: OrderRepo) {
        seed()
    }

    func load() async {
        let first = orders[0]
        self.reload()
        first.archive()
        orders.map { OrderRow(order: $0) }
    }

    static func == (a: OrdersModel, b: OrdersModel) -> Bool { compare(a, b) }
}

private extension OrdersModel {
    func reload() { Audit.record() }
}

enum Status: String { case open, closed }
actor Queue {}
typealias OrderID = Int

struct OrderList: View {
    var body: some View {
        List { OrderRow(order: next()) }
            .padding()
            .navigationDestination(for: Order.self) { OrderDetail(order: $0) }
    }
}

#Preview { OrderList() }
