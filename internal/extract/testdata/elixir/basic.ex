defmodule Shop.Orders do
  @moduledoc "Orders, read through a repo that config picks."

  alias Shop.{Mailer, Money}
  alias Shop.Orders.Order, as: O
  import Shop.Dates

  @behaviour Shop.Listing
  @repo Application.compile_env!(:shop, :repos)[:orders]
  @fallback Shop.Orders.MemoryRepo

  @callback count(keyword) :: integer

  @spec all(keyword) :: [O.t()]
  def all(opts) when is_list(opts), do: @repo.all(opts)
  def all(id), do: @repo.get(id)

  def total(order) do
    order.lines
    |> Enum.map(&line_total/1)
    |> Money.sum()
    |> round_up()
  end

  def recent, do: all(since: yesterday())

  def notify(order), do: Mailer.deliver(O.email(order))

  def stored(id), do: storage().fetch(id) || @fallback.get(id)

  defdelegate cancel(order), to: O, as: :void

  defp line_total(line), do: line.price * line.count

  defp round_up(amount), do: __MODULE__.Rounding.up(amount)

  defp storage, do: Application.get_env(:shop, :storage, Shop.Orders.MemoryRepo)

  defmodule Rounding do
    def up(amount), do: ceil(amount)
  end
end

defprotocol Shop.Priced do
  def price(item)
end

defimpl Shop.Priced, for: Shop.Orders.Order do
  def price(order), do: Shop.Orders.total(order)
end
