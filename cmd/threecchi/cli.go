package main

import (
	"crypto/rand"
	"flag"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"codeberg.org/snokatt/threecchi/internal/store"
)

// stringList collects a repeatable string flag, e.g. -read used twice.
type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ", ") }
func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// configKeys are the recognised config keys; setting anything else is
// rejected so a typo never silently stores dead config.
var configKeys = []string{"region", "hostname"}

// cliStore opens the store for a CLI command without reconciling, since
// management commands only touch metadata, not the served files.
func cliStore(data string) *store.Store {
	st, err := store.Open(data)
	if err != nil {
		log.Fatal(err)
	}
	return st
}

func keyCmd(args []string) {
	if len(args) == 0 {
		log.Fatal("usage: threecchi key <add|list|rm> ...")
	}
	switch args[0] {
	case "add":
		keyAdd(args[1:])
	case "list", "ls":
		keyList(args[1:])
	case "rm", "remove":
		keyRemove(args[1:])
	default:
		log.Fatalf("unknown key command %q (add, list, rm)", args[0])
	}
}

func keyAdd(args []string) {
	fs := flag.NewFlagSet("key add", flag.ExitOnError)
	data := fs.String("data", "/data", "data directory")
	id := fs.String("id", "", "access key id (generated if empty)")
	secret := fs.String("secret", "", "secret key (generated if empty)")
	var read, write stringList
	fs.Var(&read, "read", "read scope regex over \"bucket/key\" (repeatable)")
	fs.Var(&write, "write", "write scope regex over \"bucket/key\" (repeatable)")
	fs.Parse(args)

	for _, p := range append(append(stringList{}, read...), write...) {
		if _, err := regexp.Compile(p); err != nil {
			log.Fatalf("invalid scope pattern %q: %v", p, err)
		}
	}
	if *id == "" {
		*id = rand.Text()
	}
	if *secret == "" {
		*secret = rand.Text()
	}

	st := cliStore(*data)
	defer st.Close()
	if _, ok := st.GetAPIKey(*id); ok {
		log.Fatalf("api key %q already exists; remove it first", *id)
	}
	k := store.APIKey{ID: *id, Secret: *secret, Read: read, Write: write, Created: time.Now()}
	if err := st.PutAPIKey(k); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("access key id: %s\nsecret key:    %s\n", k.ID, k.Secret)
}

func keyList(args []string) {
	fs := flag.NewFlagSet("key list", flag.ExitOnError)
	data := fs.String("data", "/data", "data directory")
	fs.Parse(args)

	st := cliStore(*data)
	defer st.Close()
	keys := st.ListAPIKeys()
	if len(keys) == 0 {
		fmt.Println("no api keys")
		return
	}
	for _, k := range keys {
		fmt.Printf("%s\n  read:  %s\n  write: %s\n", k.ID, scopeStr(k.Read), scopeStr(k.Write))
	}
}

func scopeStr(p []string) string {
	if len(p) == 0 {
		return "(none)"
	}
	return strings.Join(p, ", ")
}

func keyRemove(args []string) {
	fs := flag.NewFlagSet("key rm", flag.ExitOnError)
	data := fs.String("data", "/data", "data directory")
	fs.Parse(args)
	if fs.NArg() != 1 {
		log.Fatal("usage: threecchi key rm [-data DIR] ACCESS_KEY_ID")
	}

	st := cliStore(*data)
	defer st.Close()
	ok, err := st.DeleteAPIKey(fs.Arg(0))
	if err != nil {
		log.Fatal(err)
	}
	if !ok {
		log.Fatalf("no such api key: %s", fs.Arg(0))
	}
	fmt.Printf("removed %s\n", fs.Arg(0))
}

func configCmd(args []string) {
	if len(args) == 0 {
		log.Fatal("usage: threecchi config <get|set|list> ...")
	}
	switch args[0] {
	case "set":
		configSet(args[1:])
	case "get":
		configGet(args[1:])
	case "list", "ls":
		configList(args[1:])
	default:
		log.Fatalf("unknown config command %q (get, set, list)", args[0])
	}
}

func configSet(args []string) {
	fs := flag.NewFlagSet("config set", flag.ExitOnError)
	data := fs.String("data", "/data", "data directory")
	fs.Parse(args)
	if fs.NArg() != 2 {
		log.Fatal("usage: threecchi config set [-data DIR] KEY VALUE")
	}
	key, value := fs.Arg(0), fs.Arg(1)
	if !knownConfigKey(key) {
		log.Fatalf("unknown config key %q (known: %s)", key, strings.Join(configKeys, ", "))
	}

	st := cliStore(*data)
	defer st.Close()
	if err := st.SetConfig(key, value); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s = %s\n", key, value)
}

func configGet(args []string) {
	fs := flag.NewFlagSet("config get", flag.ExitOnError)
	data := fs.String("data", "/data", "data directory")
	fs.Parse(args)
	if fs.NArg() != 1 {
		log.Fatal("usage: threecchi config get [-data DIR] KEY")
	}

	st := cliStore(*data)
	defer st.Close()
	switch key := fs.Arg(0); key {
	case "region":
		fmt.Println(st.Region()) // effective value: default when unset or empty
	default:
		if v, ok := st.GetConfig(key); ok {
			fmt.Println(v)
		} else {
			fmt.Println("(unset)")
		}
	}
}

func configList(args []string) {
	fs := flag.NewFlagSet("config list", flag.ExitOnError)
	data := fs.String("data", "/data", "data directory")
	fs.Parse(args)

	st := cliStore(*data)
	defer st.Close()
	fmt.Printf("region = %s\n", st.Region())
	fmt.Printf("hostname = %s\n", st.Hostname())
}

func knownConfigKey(key string) bool {
	for _, k := range configKeys {
		if k == key {
			return true
		}
	}
	return false
}
