FROM scratch
COPY food-shelf /food-shelf
COPY www /www
EXPOSE 8090/tcp
ENTRYPOINT ["/food-shelf"]
CMD ["-mode", "web", "-host", "0.0.0.0", "-port", "8090", "-static", "/www", "-data", "/data"]
