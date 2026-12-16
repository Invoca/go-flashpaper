//Ryan Huber rhuber@gmail.com - 2016

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

const MAXUPLOADSIZE = 104857600 //10mb
const MAXHOURSTOKEEP = 24.0     //colloquially: "a day"
const SECRETSTOREKEY = 234      //if you don't know what this is, don't worry about it

//Because typing this over and over is silly
type smap map[string]*secret

//Secrets are this
type secret struct {
	Id   string `json:"id"`
	Type string `json:"type"`
	Data []byte `json:"data"`
	time time.Time
	Name string `json:"name"`
}

//Clear the actual bytes in memory .. hopefully.
func (s *secret) Wipe() {
	for i, _ := range s.Data {
		s.Data[i] = 0
	}
}

func NewSecret() *secret {
	id, err := randPathString()
	if err != nil {
		log.Fatal(err)
	}
	return &secret{Id: id, time: time.Now()}
}

func secretHandler(w http.ResponseWriter, r *http.Request) {

	secrets := r.Context().Value(SECRETSTOREKEY).(smap)

	path := r.URL.Path[1:]
	r.ParseForm()

	isShare, _ := regexp.MatchString("^share/", path)
	isRoot, _ := regexp.MatchString("^$", path)
	isAdd, _ := regexp.MatchString("^add$", path)
	isAddfile, _ := regexp.MatchString("^addfile$", path)
	isFavicon, _ := regexp.MatchString("^favicon.ico$", path)

	//prevent slackbot from exploding links when posted to a channel
	if strings.Contains(r.UserAgent(), "Slack") {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case "GET":
		switch {
		case isShare:
			secretID := path[6:]
			sec, ok := popSecret(secrets, secretID)
			if ok {
				log.Print(fmt.Sprintf("%s ->> %s\n", secretID, r.Header))
				defer sec.Wipe()
				//If this is a file, set to octet-stream to force download
				//Otherwise just print the data
				if sec.Type == "file" {
					w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s", sec.Name))
					w.Header().Set("Content-Type", "application/octet-stream")
					w.Write(sec.Data)
				} else {
					fmt.Fprintf(w, "%s", sec.Data)
				}
			} else {
				http.NotFound(w, r)
				fmt.Fprintf(w, "The requested paper has expired or viewed by someone else.")
			}
		case isFavicon:
			return
		case isRoot:
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, lackofstyle+index+endofstyle)
		case isAdd:
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, lackofstyle+inputtextform+endofstyle)
		case isAddfile:
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, lackofstyle+inputfileform+endofstyle)
		default:
			{
				http.NotFound(w, r)
				fmt.Fprintf(w, "The requested paper has expired or viewed by someone else.")
			}
		}

	case "POST":
		//I could lock on adding things to the map, but i'm not gonna.
		//If randomString() collides, sorry...?
		switch {
		case isAdd:
			for k, v := range r.Form {
				if k == "secret" {
					v := strings.Join(v, "")
					secret := NewSecret()
					secrets[secret.Id] = secret
					secrets[secret.Id].Data = []byte(v)

					shareable(secret.Id, w, r)
				} else {
					fmt.Fprintf(w, "no secret provided.")
				}
			}
		case isAddfile:
			f, h, _ := r.FormFile("file")
			defer f.Close()
			d := new(bytes.Buffer)

			//Limit the size of uploads. We aren't made of money.
			mb := http.MaxBytesReader(w, f, MAXUPLOADSIZE)
			_, err := io.Copy(d, mb)
			if err != nil {
				fmt.Fprintf(w, lackofstyle+uploaderror+endofstyle)
				return
			}
			secret := NewSecret()
			secrets[secret.Id] = secret
			secrets[secret.Id].Type = "file"
			secrets[secret.Id].Data = d.Bytes()
			secrets[secret.Id].Name = h.Filename

			shareable(secret.Id, w, r)
		}
	default:
		http.NotFound(w, r)
	}
}

func shareable(id string, w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html")

	proto := "https"
	if r.TLS == nil {
		proto = "http"
	}
	ret := fmt.Sprintf(lackofstyle+shareform+endofstyle, proto, r.Host, id, MAXHOURSTOKEEP)
	fmt.Fprintf(w, ret)
}

//This generates a (crypto) random 32 byte string for the path
func randPathString() (string, error) {
	rb := make([]byte, 32)
	_, err := rand.Read(rb)
	s := fmt.Sprintf("%x", rb)
	if err == nil {
		return s, nil
	}
	return "", errors.New("could not generate random string")
}

func popSecret(secrets smap, sec string) (secret, bool) {
	//It is important to use the mutex here, otherwise a race condition
	//could lead to the ability to read the secret twice.
	//This would defeat the whole purpose of flashpaper...
	mu.Lock()
	defer mu.Unlock()
	val, ok := secrets[sec]
	if ok {
		delete(secrets, sec)
	} else {
		return secret{}, false
	}
	return *val, ok
}

//Runs every 1 second(s) to remove things that haven't been read and are expired
func janitor(secrets smap) {
	for {
		for k, v := range secrets {
			duration := time.Since(v.time)
			if duration.Hours() > MAXHOURSTOKEEP {
				sec, _ := popSecret(secrets, k)
				sec.Wipe()
			}
		}
		//Sleep one second
		time.Sleep(1000000000)
	}
}

func contextify(fn func(w http.ResponseWriter, r *http.Request), secrets smap) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c := context.WithValue(r.Context(), SECRETSTOREKEY, secrets)
		fn(w, r.WithContext(c))
	}
}

//ya ya ya, globals are bad, but this is a lock.
var mu = &sync.Mutex{}

func main() {

	//set up the map that stores secrets
	secrets := smap{}

	//launch the janitor to remove secrets that haven't been retrieved
	go janitor(secrets)

	//this handles all http requests. secretHandler uses a big stupid case statement.
	http.HandleFunc("/", contextify(secretHandler, secrets))

	//You can uncomment the non TLS version of ListenAndServe and
	//run this without TLS if you have taken leave of your senses.
	//err := http.ListenAndServe(":8080", nil)
	err := http.ListenAndServeTLS(":8443", "server.crt", "server.key", nil)
	if err != nil {
		fmt.Printf("main(): %s\n", err)
		fmt.Printf("Errors usually mean you don't have the required server.crt or server.key files.\n")
	}
}

//That's right friend, all the terrible HTML is right here in the source.
const lackofstyle = `
<html><head><title>Invoca Flashpaper</title></head>
<style>
* { font-family: "Raleway", "HelveticaNeue", "Helvetica Neue", Helvetica, Arial, sans-serif; }
body { background: #f2f2f2; margin: 0; color: #333; }
header { background: #fff; border-bottom: 1px solid #ddd; padding: 12px 24px; display: flex; align-items: center; justify-content: center; }
header img { height: 40px; width: 40px; margin-right: 12px; }
header span { font-size: 24px; font-weight: 600; }
form { margin: 24px auto; }
label { display: block; margin-bottom: 8px; font-weight: 600; }
textarea { margin-bottom: 16px; padding: 8px; }
input[type=submit] { margin: 8px; padding: 10px 20px; background: #0b5cff; color: #fff; border: 0; border-radius: 4px; font-size: 15px; cursor: pointer; }
.linkbox { display: inline-block; border: 1px solid #ccc; background: #fff; border-radius: 6px; padding: 8px 16px; margin: 16px 0; }
.linkbox h2 { display: inline-block; margin: 0 12px 0 0; font-size: 20px; }
.linkbox button { border: 0; background: none; cursor: pointer; font-size: 20px; }
</style>
<body>
<header><img src="data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAADwAAAA8CAYAAAA6/NlyAAAFjUlEQVR4nOyaaUwUZxjH/3vMyqEoCnLqKrKKYN0SDbVYIKZprbVWtFFTazzSmrRNWqMmpkFsP9jD9kNjbD8YIGmFxg+mGq3KZVMNiql0hSqgu4IoCMiiLrCyBzu7azObPkmPPWdndGvn98yH5/m/m3nff+adnXcOOf5nSIYlw5JhybBkWDIcQYaVlAhGUvxkjI9JBsCQxBMHRq1GGIdMJESG4SiVCkXaYizKWY3smYWIGZdCTYJgG7uL9lsNuNB6DI2tx2F3OKiJDzJKQoZRKlBc8B7eKCxBbLSwJn1hsfXjaMMXOH7+IFink2TxDc9M0WDX+sNIT1xI0mPlzqAOXx1ej9sDHSSJZzhXU4DSjSegYuJJeiI42CF8WrkSLR3nSQoGBSVBoc18Hns21ULFTCTpiaFQRGPxM2vQ0XsOA6ZekoU7wlPjU3DgwxbERieRFBFYbEZsO5AL49BdkoS5Dm9fUx5xZrmNG9OOdeWQySCc4ULtMszLWE5lxJE9YzkK5i+jMvzr8NoluykNyENrPzr7LuLBiAlOF6mhoVQAUybGIzNtMSbEpJLsl7VLStFwpYZK/oZnT8uBOnkxlT6xO4ZwqHYb6i4dBuvi6fQfoZDLsTTvLWx5dT+iVJNJ9oo6OR+zp2Xjxp1rJPGb0ouyiyn1CWe2pKwQpy5WCWaW21xuN6p/rUJJWZGnj0Dk5xSHfw7nzHyBUp8cqtmBjt42KgWH2/eh2u1U+mTujAJK+RtWJ+VQ6hXunK1rqqJSNOqafvD0Fc5YAxpWyIGYqGS/hvU9DYJOY1/BOl2evvzBjVUhD8NwXCwDmcz/bd6DkXuUik6gvrixcmPmbZjPWvvJIwvH8FMXkmHJsGRYMvwUGXYGsaBglP6v00ISTF+s08Xf8EOrCy63mUqvqJPmUio66qRsSr3idpsxagvDMLcZTbco9Qp3z5qeOJ1K0eD6yEzLp9IrA6YuSvkb7urXUeodmRLvrtwf7CMWXnD75vqAzP/9e1d/M6X8Df/eWU+pT7SZq7Bz3TdglIEfKITKOEaJneu+9fQRCJ2hPqx1pyfGR8eiqrQfSkUcST4ZHGrDiQv70drVgJHREZJ9YrEPY4z1/upkRrIaz2pewor8bZgaP49knzhYMzZ9nopRm4UkbwQ+ItwOftZV4JXndpDkE25gW1dUUBkQk/kmyn56H41t/z4ym5d9jQVzVlMZkF+aKwKZDW5Kc3Hk7D7YHcNUCsbkuFn4aEMd9mysxJS4BJI9YbYEf9vJje3I2S+pDP/Ng9VuhdN1H7ma10kSlLRELZbmbYHVPoDOvqt/PnrNQ5a6iH7il8q6D3DZcF44w9xm6GlBRmoG0hO1JAkKo4zFwqxVyNXkw9DTiMRJ6dBmBn7WfOlaJcpPfkxl+H9af0XFMPhs6zFkTX+NJFFwuizo7G1Elvplkryi7z6F3RWr4WBZkoQ7wvTY9FzLj0hLmIrpSeK9KpXLVUiYNItKr1xsLcfeyk1gnUGbDd0wF263G42tp2Ayt2NexotglDHU9FjgXoqXnXwH39fu84wlRPgvFMYcFkQxE6gUHZO5E/W/HcSJCweDufwIa3jBnCJsX3vUM/WCxTY2iL573NIvuKMyYnFg1GZEt7Hd843H9e4rePSIWvH4DOdq8lCy4STk8miSvPPIjb77zdDpq6EznEb7LR1YV8hTUOgIzbAmfT5KN9ZA5WMqO9hhtHadgc5Qjcv6Gtw1GakpUgjesCZ9Nva+XQ8V8/e3ePeH26Az1KDp+mlcvdmIMZbX1zWRZTg1QY1PNp/xfAHAXSP1PWdxWV+NpuvV6Bnspp/9Fwi88EhNSMGuN7/D7YEbnvOxueMcrHY7NT99TBofK+rNvRTihjyUH0uGJcOSYcmwZFgyLK7hPwYAaIXJohJuZc8AAAAASUVORK5CYII=" alt="Invoca"><span>Flashpaper</span></header>
<div style="text-align:center; margin-top: 24px;">
`
const endofstyle = `
</div></body></html>
`

const index = `
<a href=/add>Share a TEXT secret.</add><br><br>
<a href=/addfile>Share a secret FILE.</add><br>
`

const inputtextform = `
<form action="/add" method="POST">
<label for="secret">Paste your secret below</label>
<textarea id="secret" name="secret" rows="20" cols="80"></textarea>
<br>
<input type=submit value="Generate Secure Link">
</form>
`

const inputfileform = `
<form action="/addfile" method="POST" enctype="multipart/form-data">
<!-- <label for="file">Filename: </label><br> -->
<input type="file" name="file" id="file">
<input type=submit value="Generate Secure Link">
</form>
`

const shareform = `
Share this link (do not click!)<br>
<div class="linkbox"><h2 id="link">%s://%s/share/%s</h2>
<button type="button" title="Copy to clipboard" onclick="navigator.clipboard.writeText(document.getElementById('link').textContent);this.textContent='\u2713 Copied'">&#128203;</button></div>
<br>THIS LINK WILL EXPIRE IN %.0f HOURS<br><br>
<a href="/">Share Another Secret</a>
`

const uploaderror = `
<h2>Upload too large.</h2>
<a href="/">Share Another Secret</a>
`
