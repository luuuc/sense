package elixir

import (
	"fmt"
	"testing"
)

func TestACallOnAConfigKeyGoesOutUnderTheKey(t *testing.T) {
	for _, tc := range []struct {
		head, body string
		want       []string
	}{
		{"@repo Application.compile_env!(:shop, :repo)", "@repo.all()", []string{"calls elixir-config:shop.repo#all"}},
		{"@repo Application.compile_env(:shop, :repo, Shop.Memory)", "@repo.all()",
			[]string{"calls Shop.Memory.all", "calls elixir-config:shop.repo#all"}},
		{"@repo Application.compile_env!(:shop, :repos)[:orders]", "@repo.all()", []string{"calls elixir-config:shop.repos.orders#all"}},
		{"@repo Application.compile_env!(:shop, [:repos, :orders])", "@repo.all()", []string{"calls elixir-config:shop.repos.orders#all"}},
		{"@repo Application.compile_env!(:shop, Shop.Repo)", "@repo.all()", []string{"calls elixir-config:shop.Shop.Repo#all"}},
		{"@repo Application.compile_env!(:shop, [:repos, 1])", "@repo.all()", nil},
		{"@repo Application.compile_env!(shop, :repo)", "@repo.all()", nil},
		{"@repo Application.compile_env!(:shop)", "@repo.all()", nil},
		{"@repo Other.compile_env!(:shop, :repo)", "@repo.all()", nil},
		{"@repo Application.put_env(:shop, :repo)", "@repo.all()", nil},
		{"@repo Shop.Memory", "@repo.all()", []string{"calls Shop.Memory.all"}},
		{"@repo __MODULE__", "@repo.all()", []string{"calls Shop.Cart.all"}},
		{"@repo 1", "@repo.all()", nil},
		{"@repo Shop.Memory", "@repo[:x].all()", nil},
		{"", "@unknown.all()", nil},
		{"", "pick(1).(2, 3).all()", []string{"calls pick"}},
		{"", "pick(1)(2, 3).all()", []string{"calls pick"}},
		{"", "Application.get_env(:shop, :repo).all()", []string{"calls Application.get_env", "calls elixir-config:shop.repo#all"}},
		{"", "Application.fetch_env!(:shop, :repo).all()", []string{"calls Application.fetch_env!", "calls elixir-config:shop.repo#all"}},
		// A small function that hands back the module.
		{"defp repo, do: Application.get_env(:shop, :repo)", "repo().all()", []string{"calls repo", "calls elixir-config:shop.repo#all"}},
		{"defp repo do\n    Application.get_env(:shop, :repo, Shop.Memory)\n  end", "repo().all()",
			[]string{"calls repo", "calls Shop.Memory.all", "calls elixir-config:shop.repo#all"}},
		{"defp repo do\n    log()\n    Shop.Memory\n  end", "repo().all()", []string{"calls repo"}},
		{"defp repo(x), do: Shop.Memory", "repo(1).all()", []string{"calls repo"}},
		{"defp repo, do: Shop.Memory", "repo(1).all()", []string{"calls repo"}},
	} {
		r := bodyOf(t, "  "+tc.head, "    "+tc.body)
		equal(t, r.from("Shop.Cart.go"), tc.want...)
	}
}

func TestConfigFilesSayWhichModuleAKeyNames(t *testing.T) {
	src := `import Config
config :shop, :repo, Shop.Orders.Repo
config :shop, repos: [orders: Shop.Orders.Repo, lines: [Shop.Lines.Repo, Shop.Lines.Cache]], name: "shop"
config :shop, Shop.Mailer, adapter: Shop.Mail.Smtp, "retry": Shop.Mail.Retry
config :shop, :stores, [a: Shop.StoreA]
if config_env() == :prod do
  config :shop, :bank, Shop.Bank.Live
end
config :shop
config "shop", :repo, Shop.Never
config :shop, :port, 4000
`
	want := []string{
		"shop.repo=Shop.Orders.Repo", "shop.repos.orders=Shop.Orders.Repo",
		"shop.repos.lines=Shop.Lines.Repo", "shop.repos.lines=Shop.Lines.Cache",
		"shop.Shop.Mailer.adapter=Shop.Mail.Smtp", "shop.Shop.Mailer.retry=Shop.Mail.Retry",
		"shop.stores.a=Shop.StoreA", "shop.bank=Shop.Bank.Live",
	}
	for file, read := range map[string]bool{
		"config/config.exs":            true,
		"apps/shop/config/runtime.exs": true,
		"config/test.exs":              false, // names the mocks
		"config/config.ex":             false,
		"lib/config.exs":               false,
	} {
		var got []string
		for _, c := range parseFile(t, file, src).file.Config {
			got = append(got, fmt.Sprintf("%s=%s", c.Key, c.Module))
		}
		if read {
			equal(t, got, want...)
		} else {
			equal(t, got)
		}
	}
}
