PREFIX ?= /usr/local
BINDIR ?= $(PREFIX)/bin

.PHONY: build install uninstall test clean

build:
	go build -trimpath -ldflags "-s -w" -o dishop .

install: build
	install -Dm755 dishop $(DESTDIR)$(BINDIR)/dishop

uninstall:
	rm -f $(DESTDIR)$(BINDIR)/dishop

test:
	go vet ./...
	go test ./...

clean:
	rm -f dishop
